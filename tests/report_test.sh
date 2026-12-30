#!/usr/bin/env bash
# Proves the checks of scripts/report.sh on a copy of the repository: each one
# must report its planted violation, and must stay quiet on clean code that
# comes close to it. Not part of scripts/check.sh, because no report-only
# check may block. Takes some minutes; needs the network on a first run.
#
#   tests/report_test.sh [CHECK...]
set -euo pipefail
repo="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
copy=$tmp/repo
mkdir "$copy"
(cd "$repo" && git ls-files -z -co --exclude-standard | tar --null --ignore-failed-read -T - -c 2>/dev/null) | tar -x -C "$copy"
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
export GIT_CONFIG_GLOBAL=/dev/null
g() { git -C "$copy" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }
g init -q -b main
g add -A
g commit -q -m start
g branch start
base=start # what expect compares with

# Go load rule, as in scripts/check.sh: one wait for all runs of the report.
exec 9>> /tmp/go-heavy.lock
flock 9
export GO_HEAVY_LOCK=$tmp/lock

failed=0
only=" $* "
wanted() { [ "$only" = "  " ] || [[ $only == *" $1 "* ]]; }

# report CHECK: runs one check; keeps its output in $out, its exit code in $code.
report() {
  code=0
  out=$(bash "$copy/scripts/report.sh" --base "$base" "$1" 2>&1) || code=$?
}
# holds NAME HEADLINE [FINDING]: the report ended with 0 and its closing line,
# its headline contains HEADLINE, and FINDING is printed (without FINDING, no
# finding is).
holds() {
  if [ $code -eq 0 ] && [ "$(tail -n 1 <<< "$out")" = "Report finished." ] && grep -qF -- "$2" <<< "$out" &&
    if [ -n "${3:-}" ]; then grep -qE -- "^  .*$3" <<< "$out"; else ! grep -q '^  ' <<< "$out"; fi; then
    echo "ok   $1"
  else
    echo "FAIL $1 (exit $code)"; sed 's/^/     /' <<< "$out"; failed=1
  fi
}
expect() { report "$2"; holds "$1" "$3" "${4:-}"; } # expect NAME CHECK HEADLINE [FINDING]
reset() { base=start; g reset -q --hard start; g clean -qfdx; }
put() { mkdir -p "$(dirname "$copy/$1")"; cat > "$copy/$1"; }

if wanted race; then
  reset
  planted() { # planted BEFORE AFTER: a counter that two goroutines change
    put internal/planted/planted.go <<EOF
package planted

import "sync"

func Count() int {
	var mu sync.Mutex
	var wg sync.WaitGroup
	n := 0
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			$1
			n++
			$2
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	return n
}
EOF
    put internal/planted/planted_test.go <<'EOF'
package planted

import "testing"

func TestCount(t *testing.T) { Count() }
EOF
  }
  planted 'mu.Lock()' 'mu.Unlock()'
  expect "race: locked counter is quiet" race "race: 0 found, in internal/planted,"
  planted '' ''
  expect "race: unlocked counter is reported" race "race: 1 found, in internal/planted," 'data race: internal/planted/planted.go:14 and internal/planted/planted.go:14$'
  planted 'mu.Lock()' 'mu.Unlock()'
  echo 'func TestFails(t *testing.T) { t.Fatal("no race here") }' >> "$copy/internal/planted/planted_test.go"
  expect "race: failure without a race is told apart" race "race: 1 found" 'no race, but fails with the detector on: TestFails$'
  echo 'var broken int = "x"' >> "$copy/internal/planted/planted.go"
  expect "race: package that does not build is not quiet" race "race: DID NOT RUN" 'build failed'
  # A crash beside a race: the race must not hide it.
  planted '' ''
  put internal/crashes/crashes.go <<'EOF'
package crashes

import "sync"

var mu sync.Mutex
EOF
  put internal/crashes/crashes_test.go <<'EOF'
package crashes

import (
	"testing"
	"time"
)

func TestCrash(t *testing.T) {
	mu.Lock()
	go func() { panic("planted") }()
	time.Sleep(time.Minute)
}
EOF
  report race
  holds "race: a race beside a crash is reported" "race: 1 found, in internal/crashes internal/planted, not compared with the base, some code was NOT CHECKED" 'data race: internal/planted/planted.go:14'
  holds "race: a crash beside a race is named" "NOT CHECKED" 'NOT CHECKED: internal/crashes: did not run to the end \(panic: planted\)$'
  out=$(sed '/NOT CHECKED: internal\/crashes:/d; s/, some code was NOT CHECKED//' <<< "$out")
  if grep 'NOT CHECKED' <<< "$out"; then echo "FAIL race: only the crash is named"; failed=1; else echo "ok   race: only the crash is named"; fi
  reset
  # The product starts no goroutine here; only its test does.
  put internal/planted/planted.go <<'EOF'
package planted

var planted int

func plant() { planted++ }
EOF
  put internal/planted/planted_test.go <<'EOF'
package planted

import "testing"

func TestPlant(t *testing.T) {
	done := make(chan bool)
	go func() {
		plant()
		done <- true
	}()
	plant()
	<-done
}
EOF
  expect "race: race that only a concurrent test shows is reported" race "race: 1 found, in internal/planted, not compared with the base (" 'data race: internal/planted/planted.go:5 and internal/planted/planted.go:5$'
  reset
  echo "A line." >> "$copy/README.md"
  expect "race: documentation change is skipped" race "race: skipped"
fi

if wanted dead; then
  reset
  put internal/glob/planted.go <<'EOF'
package glob

func plantedUsed() int { return 1 }
EOF
  put internal/glob/planted_test.go <<'EOF'
package glob

import "testing"

func TestPlanted(t *testing.T) { plantedUsed() }
EOF
  expect "dead: function that a test uses is quiet" dead "dead code: 0 new"
  # The violation is in a file that the change does not touch.
  g add -A; g commit -q -m caller; base=HEAD
  rm "$copy/internal/glob/planted_test.go"
  expect "dead: function that lost its last caller is reported" dead "dead code: 1 new" 'internal/glob/planted.go:3 plantedUsed$'
fi

block() { # block NAME OPERATOR: a function of a bit more than 100 tokens
  echo "func $1(in []int) int {"
  echo "	n := 0"
  for i in 1 2 3 4 5 6; do
    echo "	for i, v := range in {"
    echo "		if v > $i && i < len(in) {"
    echo "			n $2 v * $i"
    echo "		}"
    echo "	}"
  done
  printf '\treturn n\n}\n'
}

if wanted dup; then
  reset
  { printf 'package glob\n\n'; block plantedA +=; } | put internal/glob/planted.go
  expect "dup: one copy is quiet" dup "0 new"
  { printf 'package pathclass\n\n'; block plantedB +=; } | put internal/pathclass/planted.go
  expect "dup: second copy with another name is reported" dup "1 new" 'internal/glob/planted.go:[0-9-]* = internal/pathclass/planted.go'
  g add -A; g commit -q -m pair; base=HEAD
  # A checkout in an ignored directory is not the repository's own code.
  echo /planted-ignored/ >> "$copy/.gitignore"
  { printf 'package glob\n\n'; block plantedA +=; } | put planted-ignored/planted.go
  expect "dup: ignored directory is quiet" dup "0 new"
  printf 'package glob\n\nfunc broken( {\n' | put internal/glob/broken.go
  expect "dup: file that does not parse is named" dup "NOT CHECKED" 'NOT CHECKED: internal/glob/broken.go:3:'
  rm "$copy/internal/glob/broken.go"
  { printf 'package glob\n\n'; block plantedC "= n + 2 *"; } | put internal/glob/more.go
  { printf 'package pathclass\n\n'; block plantedD "= n + 2 *"; } | put internal/pathclass/more.go
  expect "dup: more copies between the same packages are counted once" dup "1 new" 'alike, [0-9]+ before\)$'
fi

long() { # long N: a function with a body of N lines
  printf 'package glob\n\nfunc planted() int {\n\tn := 0\n'
  for _ in $(seq $(($1 - 2))); do printf '\tn++\n'; done
  printf '\treturn n\n}\n'
}

if wanted long; then
  reset
  long 80 | put internal/glob/planted.go
  expect "long: 80 lines is quiet" long "0 new"
  long 81 | put internal/glob/planted.go
  expect "long: 81 lines is reported" long "1 new" 'internal/glob/planted.go:3 planted: 81 lines$'
  mv "$copy/internal/glob/planted.go" "$copy/internal/glob/planted_windows.go"
  expect "long: function for another system is reported" long "1 new" 'internal/glob/planted_windows.go:3 planted: 81 lines$'
  mv "$copy/internal/glob/planted_windows.go" "$copy/internal/glob/planted.go"
  printf 'package glob\n\nfunc broken( {\n' | put internal/glob/broken.go
  report long
  holds "long: finding beside a file that does not parse is reported" "1 new, " 'internal/glob/planted.go:3 planted: 81 lines$'
  holds "long: file that does not parse is named" "some code was NOT CHECKED" 'NOT CHECKED: internal/glob/broken.go'
  rm "$copy/internal/glob/broken.go"
  g add -A; g commit -q -m long; base=HEAD
  long 85 | put internal/glob/planted.go
  expect "long: function that grew is reported" long "1 new" 'internal/glob/planted.go:3 planted: 85 lines \(was 81\)$'
fi

if wanted skips; then
  reset
  # Move a skip down its file, and name one in a comment. The file is planted,
  # so that this proof does not depend on a real test.
  printf 'package glob\n\nfunc a(t *testing.T) {\n\tt.Skip("moves")\n}\n' | put internal/glob/moved_test.go
  g add -A; g commit -q -m skip; base=HEAD
  printf 'package glob\n\nfunc a(t *testing.T) {\n}\n\n// t.Skip("only a comment")\nfunc b(t *testing.T) {\n\tt.Skip("moves")\n}\n' | put internal/glob/moved_test.go
  expect "skips: moved skip and comment are quiet" skips "skipped tests: 0 new"
  reset
  put internal/glob/planted_test.go <<'EOF'
package glob

import "testing"

func TestPlanted(t *testing.T) {
	t.Skip("later")
}
EOF
  expect "skips: new skip is reported" skips "skipped tests: 1 new" 'internal/glob/planted_test.go:6 t.Skip\("later"\)$'
  sed -i 's|^\tt.Skip.*|\tif _, e := os.Stat("/proc/self"); e != nil { t.Skip("later") }|' "$copy/internal/glob/planted_test.go"
  expect "skips: skip after a slash on its line is reported" skips "skipped tests: 1 new" 'internal/glob/planted_test.go:6 if '
fi

if wanted suppress; then
  reset
  printf 'package glob\n\n// This linter note suppresses nothing.\nvar planted = 1\n' | put internal/glob/planted.go
  expect "suppress: ordinary comment is quiet" suppress "lint suppressions: 0 new"
  # Built from parts, so that this file does not match the check.
  for mark in '//no''lint:unused' '//li''nt:ignore U1000 x' '//exhaustive'':ignore' '//revive'':disable' '// revive'':disable-next-line:function-length' '// no''lint' '// #no''sec G204'; do
    printf 'package glob\n\nvar planted = 1 %s\n' "$mark" | put internal/glob/planted.go
    expect "suppress: $mark is reported" suppress "lint suppressions: 1 new" 'internal/glob/planted.go:3 '
  done
  rm "$copy/internal/glob/planted.go"
  printf '#!/bin/sh\n# shellcheck'' disable=SC2086\necho $1\n' | put scripts/planted.sh
  expect "suppress: shellcheck mark is reported" suppress "lint suppressions: 1 new" 'scripts/planted.sh:2 '
fi

if wanted imports; then
  reset
  bad() { printf 'package %s\n\nimport _ "%s"\n' "$2" "$3" | put "internal/$1/planted.go"; }
  mod=github.com/stanlrt/spindle/internal
  bad workspace workspace $mod/model
  bad chart chart strings
  bad glob glob os
  bad stamp stamp $mod/fuzz/oracle
  printf 'package graph\n\nimport _ "os"\n' | put internal/graph/planted_test.go
  expect "imports: allowed imports are quiet" imports "imports: 0 against"
  reset
  cases=$(cat <<EOF
workspace planted workspace $mod/glob workspace
workspace planted_windows workspace $mod/pathclass workspace
harness planted harness $mod/config harness-registry
engine planted engine $mod/harness/claudecode engine
chart planted chart os no-io
graph planted graph os/exec no-io
glob planted glob $mod/termwidth glob-flock
flock planted flock $mod/termwidth glob-flock
metrics planted metrics $mod/config metrics
metrics planted_darwin metrics $mod/plan metrics
termwidth planted termwidth $mod/testutil testutil
stamp planted stamp $mod/fuzz fuzz
ask planted ask $mod/session/fake session-tests
atomicfile planted atomicfile $mod/session/sessiontest session-tests
EOF
  )
  while read -r dir file pkg path list; do
    printf 'package %s\n\nimport _ "%s"\n' "$pkg" "$path" | put "internal/$dir/$file.go"
  done <<< "$cases"
  report imports
  while read -r dir file pkg path list; do
    holds "imports: $dir importing $path is reported ($file.go)" "imports: $(wc -l <<< "$cases") against the rules in .depguard.yml, not compared with the base (" "internal/$dir/$file.go:3 .*$path.*'$list'"
  done <<< "$cases"
  # A package that does not compile beside a violation.
  reset
  bad workspace workspace $mod/glob
  echo 'var broken int = "x"' >> "$copy/internal/chart/chart.go"
  report imports
  holds "imports: violation beside a broken package is reported" "imports: 1 against the rules in .depguard.yml, not compared with the base, some code was NOT CHECKED" "internal/workspace/planted.go:3 "
  holds "imports: broken package beside a violation is named" "NOT CHECKED" "NOT CHECKED: for linux: $mod/chart and all that import them"
fi

if wanted edges; then
  reset
  printf 'package glob\n\nimport _ "os"\n' | put internal/glob/planted.go
  printf 'package glob\n\nimport _ "github.com/stanlrt/spindle/internal/testutil"\n' | put internal/glob/planted_test.go
  expect "edges: standard library and test imports are quiet" edges "imports between packages: 0 new"
  printf 'package glob\n\nimport _ "github.com/stanlrt/spindle/internal/termwidth"\n' | put internal/glob/planted.go
  expect "edges: new link is reported" edges "imports between packages: 1 new" 'internal/glob imports internal/termwidth$'
  mv "$copy/internal/glob/planted.go" "$copy/internal/glob/planted_windows.go"
  expect "edges: new link on another system is reported once" edges "imports between packages: 1 new" 'internal/glob imports internal/termwidth$'
  sed -i '1i //go:build planted\n' "$copy/internal/glob/planted_windows.go"
  expect "edges: file that no system builds is named" edges "0 new, " 'NOT CHECKED: internal/glob/planted_windows.go, which none of '
fi

# A tool that breaks must not look like clean code.
if wanted broken; then
  reset
  long 10 | put internal/glob/planted.go
  mkdir "$tmp/bin"
  printf '#!/bin/sh\necho "proxy is down" >&2\nexit 1\n' > "$tmp/bin/go"
  chmod +x "$tmp/bin/go"
  for c in race dead dup long imports edges; do
    PATH="$tmp/bin:$PATH" expect "broken: $c says that it did not run" "$c" "DID NOT RUN" "proxy is down"
  done
  TMPDIR=$tmp/none expect "broken: no temporary directory" skips "skips: DID NOT RUN: mktemp: "
  printf '#!/bin/sh\necho "disk is full" >&2\nexit 1\n' > "$tmp/bin/tar"
  chmod +x "$tmp/bin/tar"
  PATH="$tmp/bin:$PATH" expect "broken: no copy of the merge base" skips "skips: DID NOT RUN: no copy of the merge base: disk is full"
fi

if wanted messages; then
  reset
  expect "messages: no change at all" edges "imports between packages: skipped, nothing changed"
  echo "A line." >> "$copy/README.md"
  expect "messages: only documentation" edges "imports between packages: skipped, only documentation changed"
  # More findings than fit a short list are all printed.
  { printf 'package glob\n\n'; for i in $(seq 25); do echo "func s$i(t *testing.T) { t.Skip($i) }"; done; } | put internal/glob/planted_test.go
  expect "messages: the last of 25 findings is printed" skips "skipped tests: 25 new" 't.Skip\(25\)'
  code=0
  out=$(cd "$copy/scripts" && bash report.sh --nope 2>&1) || code=$?
  if [ $code -eq 2 ] && grep -qF 'scripts/report.sh [--base REF]' <<< "$out"; then echo "ok   messages: usage from another directory"
  else echo "FAIL messages: usage from another directory (exit $code)"; sed 's/^/     /' <<< "$out"; failed=1; fi
fi

# The steps of the workflow, run as GitHub runs them (bash -e), on stand-ins
# for the report and the proofs.
if wanted workflow; then
  # step NAME: runs that step of report.yml; the summary page is $tmp/ci/summary.
  step() {
    awk -v want="- name: $1" '
      { text = $0; sub(/^ +/, "", text) }
      on && text ~ /^- (name|uses): / { exit }
      text == want { on = 1 }
      run { sub(/^          /, ""); print }
      on && text == "run: |" { run = 1 }' "$copy/.github/workflows/report.yml" > "$tmp/ci/step.sh"
    [ -s "$tmp/ci/step.sh" ] || return 99
    (cd "$copy" && BASE_REF=start RUNNER_TEMP=$tmp/ci GITHUB_STEP_SUMMARY=$tmp/ci/summary bash -e "$tmp/ci/step.sh")
  }
  # ci NAME PROVE-CODE SUMMARY-TEXT...: runs all steps, then looks for each text.
  ci() {
    local name=$1 want=$2 code=0 text ok=1
    shift 2
    rm -rf "$tmp/ci"; mkdir "$tmp/ci"
    step Report > /dev/null 2>&1 || true
    step "Prove the checks, when they changed" > /dev/null 2>&1 || code=1
    step Summary || ok=''
    [ "$code" = "$want" ] || ok=''
    for text in "$@"; do grep -qF -- "$text" "$tmp/ci/summary" || ok=''; done
    if [ -n "$ok" ]; then echo "ok   $name"
    else echo "FAIL $name (prove step $code)"; sed 's/^/     /' "$tmp/ci/summary"; failed=1; fi
  }
  stand_in() { { echo '#!/usr/bin/env bash'; cat; } | put "$1"; g add -A; g commit -q -m "$1"; }
  reset
  stand_in README.md <<< 'only this changed'
  # The report itself runs here, on a change of documentation.
  ci "workflow: unchanged checks are not proven again" 0 "dead code: skipped" "Report finished." "Proofs of the checks: The checks did not change."
  if grep -q 'CUT OFF' "$tmp/ci/summary"; then echo "FAIL workflow: whole report is not called cut off"; failed=1; else echo "ok   workflow: whole report is not called cut off"; fi
  stand_in scripts/report.sh <<< 'echo "imports: 0 against the rules"; kill -9 $$'
  stand_in tests/report_test.sh <<< 'echo "ok   one"; echo "report_test: all proofs hold"'
  ci "workflow: report that was stopped is shown as cut off" 0 "imports: 0 against" "The report was CUT OFF" "Proofs of the checks: report_test: all proofs hold"
  stand_in tests/report_test.sh <<< 'set -e; echo "ok   one"; grep -q nothing /dev/null; echo "report_test: all proofs hold"'
  ci "workflow: proofs that stop early fail the step" 1 "Proofs of the checks DID NOT FINISH"
  stand_in tests/report_test.sh <<< 'echo "FAIL one"; echo "report_test: FAILED"; exit 1'
  ci "workflow: failed proofs fail the step" 1 "Proofs of the checks: FAILED"
fi

[ $failed -eq 0 ] && echo "report_test: all proofs hold" || { echo "report_test: FAILED"; exit 1; }
