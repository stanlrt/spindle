#!/usr/bin/env bash
# Report-only checks. Findings are printed and never fail the run: the exit
# code is 0 unless the arguments are wrong. What blocks is in check.sh.
#
#   scripts/report.sh [--base REF] [--all] [CHECK...]
#
# Checks: imports edges dead dup long skips suppress race (default: all).
# A finding is printed when it is new since the merge base of HEAD and REF
# (default origin/main, else main). Uncommitted work counts as changed.
# The imports and race checks are not compared: they print all they find.
# --all prints every finding of today and skips the comparison.
#
# A check that could not run says "DID NOT RUN". One that saw only a part of
# the code says "NOT CHECKED" and names the rest. So a broken tool never looks
# like clean code. The last line is always "Report finished."
#
# Known limits: dead and race see the code as built for this system. skips
# and suppress read text and do not parse it. long leaves out files that are
# marked as generated, and functions under a revive:disable comment; suppress
# shows a new comment of that kind.
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
root=$(pwd -P)

deadcode=golang.org/x/tools/cmd/deadcode@v0.54.0
dupl=github.com/mibk/dupl@v1.1.0
revive=github.com/mgechev/revive@v1.18.0
depguard=github.com/OpenPeeDeeP/depguard/v2/cmd/depguard@v2.3.0

dup_tokens=100 # smallest duplicate, in syntax tokens
long_lines=80  # longest function body
# Together these build every product file of today. The checks of imports go
# through all of them; a file that none of them builds is named in the report.
systems=(linux darwin windows freebsd)
# Two loops that play many whole runs one after the other: about a minute
# under the detector. A run with them found no race that the rest did not.
race_skip='^(TestWorldTracksEngine|TestKnownFailingStillFail)$'

base_ref='' all='' checks=()
while [ $# -gt 0 ]; do
  case $1 in
    --base) base_ref=${2:?--base needs a ref}; shift ;;
    --all) all=1 ;;
    imports | edges | dead | dup | long | skips | suppress | race) checks+=("$1") ;;
    *) sed -n '2,/^set /s/^# \{0,1\}//p' "$root/scripts/report.sh" >&2; exit 2 ;;
  esac
  shift
done
[ ${#checks[@]} -gt 0 ] || checks=(imports edges dead dup long skips suppress race)

finish() { echo; echo "Report finished."; exit 0; }

# cannot_start WHY: without its setup, no check can be trusted.
cannot_start() {
  local c
  for c in "${checks[@]}"; do echo; echo "$c: DID NOT RUN: $1"; done
  finish
}

tmp=$(mktemp -d 2>&1) || cannot_start "$tmp"
trap 'rm -rf "$tmp"' EXIT

# Go load rule, as in check.sh. The loop at the end holds the lock for a whole
# check, because most checks run many short Go commands and a busy machine
# would make each one wait. The commands do not inherit the lock: a process
# that a test leaves behind must not keep it.
heavy() { # heavy SECONDS COMMAND...
  local limit=$1; shift
  GOFLAGS=-p=1 GOMAXPROCS=2 timeout -k 10 "$limit" "$@" 9>&-
}
go_heavy() { local limit=$1; shift; heavy "$limit" go "$@"; }

# A private index holds untracked files too, so git diff sees them and the
# real index stays as it is. It is set per call and never exported: the tests
# under the race detector run git too.
why=$({ cp "$(git rev-parse --git-path index)" "$tmp/index" &&
  GIT_INDEX_FILE=$tmp/index git add -N .; } 2>&1) || cannot_start "no private index: $why"
changes() { GIT_INDEX_FILE=$tmp/index git -c core.quotePath=false diff --no-renames --no-ext-diff --no-color "$@"; }

base=''
if [ -z "$all" ]; then
  if [ -z "$base_ref" ]; then
    base_ref=origin/main
    git rev-parse -q --verify "$base_ref^{commit}" >/dev/null || base_ref=main
  fi
  base=$(git merge-base HEAD "$base_ref" 2>/dev/null) || {
    echo "No merge base with $base_ref: every finding is listed, not only the new ones."
    base='' all=1
  }
fi
from=${base:-$(git hash-object -t tree /dev/null)}
why=$(changes --name-only "$from" 2>&1 > "$tmp/changed") || cannot_start "no list of changes: $why"
if [ -n "$base" ]; then
  why=$({ mkdir "$tmp/base" && git archive "$base" | tar -x -C "$tmp/base"; } 2>&1) ||
    cannot_start "no copy of the merge base: $why"
  echo "Report-only checks, compared with $(git rev-parse --short "$base") ($(wc -l < "$tmp/changed") files changed). Nothing here blocks."
else
  echo "Report-only checks, every finding. Nothing here blocks."
fi

# ---- output ----

# not_checked WHAT: the check at hand did not see a part of the code. This is
# the one way to say so; say prints it. $side is set while the base is read.
side=''
not_checked() { echo "$side$1" >> "$tmp/unseen"; }

# say CHECK HEADLINE [FILE-OF-FINDINGS]
say() {
  local gaps=''
  [ ! -s "$tmp/unseen" ] || gaps=', some code was NOT CHECKED'
  echo
  echo "$1: $2$gaps ($((SECONDS - began))s)"
  sort -u "$tmp/unseen" | sed 's/^/  NOT CHECKED: /'
  sed 's/^/  /' "${3:-/dev/null}"
}

# did_not_run CHECK FILE-WITH-ERRORS
did_not_run() {
  grep -v '^go: downloading' "$2" | tail -n 5 > "$tmp/why"
  : > "$tmp/unseen"
  say "$1" "DID NOT RUN" "$tmp/why"
}

# compare CHECK COMMAND: COMMAND DIR prints one finding a line as
# key<TAB>size<TAB>text. A finding is new when its key occurs more often than
# at the base, or when its size grew. Keys hold no line numbers, so code that
# only moved down a file stays quiet. When only some findings of a key are
# new, all of them are printed, with a note, because the key cannot tell which.
compare() {
  local check=$1 find=$2 total new
  if [ -z "$all" ] && [ ! -s "$tmp/changed" ]; then
    say "$check" "skipped, nothing changed"
    return
  fi
  if [ -z "$all" ] && ! grep -qv '\.md$' "$tmp/changed"; then
    say "$check" "skipped, only documentation changed"
    return
  fi
  if ! "$find" "$root" > "$tmp/head.txt" 2> "$tmp/err"; then
    did_not_run "$check" "$tmp/err"; return
  fi
  : > "$tmp/base.txt"
  side='on the merge base: '
  if [ -n "$base" ] && ! "$find" "$tmp/base" > "$tmp/base.txt" 2> "$tmp/err"; then
    side=''; did_not_run "$check on the merge base" "$tmp/err"; return
  fi
  side=''
  if ! awk -F'\t' '
    old { n[$1]++; if ($2 + 0 > size[$1]) size[$1] = $2 + 0; next }
    { h[$1]++; key[NR] = $1; s[NR] = $2 + 0; text[NR] = $3; last = NR }
    END {
      for (i = 1; i <= last; i++) {
        k = key[i]
        if (k == "") continue
        if (h[k] > n[k]) {
          print text[i] (n[k] ? " (one of " h[k] " alike, " n[k] " before)" : "")
          if (!counted[k]++) new += h[k] - n[k]
        } else if (s[i] > size[k]) { print text[i] " (was " size[k] ")"; new++ }
      }
      print new + 0 > count
    }' count="$tmp/count" old=1 "$tmp/base.txt" old='' "$tmp/head.txt" > "$tmp/new.txt" 2> "$tmp/err"; then
    did_not_run "$check" "$tmp/err"; return
  fi
  total=$(wc -l < "$tmp/head.txt") new=$(cat "$tmp/count")
  if [ -n "$all" ]; then say "$check" "$total in total" "$tmp/new.txt"
  else say "$check" "$new new, $total in total" "$tmp/new.txt"; fi
}

# ---- checks ----

# product_files DIR: the repository's own Go files without tests. Ignored
# directories and nested checkouts are not its own. The copy of the base has
# no git directory, and holds nothing else.
product_files() (
  cd "$1" || exit 1
  if [ "$1" = "$root" ]; then
    git -c core.quotePath=false ls-files -d > "$tmp/deleted" || exit 1
    git -c core.quotePath=false ls-files -co --exclude-standard -- '*.go' | grep -vxFf "$tmp/deleted"
    [ "${PIPESTATUS[0]}" -eq 0 ]
  else
    find . -name '*.go' | sed 's|^\./||'
  fi | sed '/_test\.go$/d' | sort -u
)

# list_builds DIR: writes the imports of all product files, on every system,
# to $tmp/links as "FROM TO", and names the files that no system builds.
list_builds() {
  local os
  : > "$tmp/list"
  for os in "${systems[@]}"; do
    (cd "$1" && GOOS=$os CGO_ENABLED=0 go_heavy 60 list -f '{{$p := .}}{{range .Imports}}link {{$p.ImportPath}} {{.}}{{"\n"}}{{end}}{{range .GoFiles}}file {{$p.Dir}}/{{.}}{{"\n"}}{{end}}' ./...) >> "$tmp/list" || return 1
  done
  sed -n 's/^link //p' "$tmp/list" | sort -u > "$tmp/links"
  sed -n "s|^file $(cd "$1" && pwd -P)/||p" "$tmp/list" | sort -u > "$tmp/built"
  product_files "$1" > "$tmp/files" || return 1
  # The go command itself never builds these directories and files.
  sed -E '/(^|\/)(testdata\/|[._])/d' "$tmp/files" | comm -23 - "$tmp/built" > "$tmp/unbuilt" || return 1
  while read -r file; do
    not_checked "$file, which none of ${systems[*]} builds"
  done < "$tmp/unbuilt"
}

# Imports between packages of this module, in product code. A new one is not
# wrong; it is a new link that a reviewer should see.
find_edges() (
  list_builds "$1" || exit 1
  mod=$(cd "$1" && go_heavy 60 list -m) || exit 1
  awk -v m="$mod/" 'index($2, m) == 1 {
    a = substr($1, length(m) + 1); b = substr($2, length(m) + 1)
    print a "|" b "\t0\t" a " imports " b
  }' "$tmp/links"
)

# Functions that neither main nor any test reaches. Without -test the tool
# also lists all of the test support code, which nobody should delete.
find_dead() (
  cd "$1" && go_heavy 300 run "$deadcode" -test ./... > "$tmp/raw" || exit 1
  awk '{
    file = $1; sub(/:.*/, "", file)
    dir = file; sub(/\/[^\/]*$/, "", dir)
    name = $0; sub(/.*unreachable func: /, "", name)
    where = $1; sub(/:[0-9]+:$/, "", where)
    print dir "|" name "\t0\t" where " " name
  }' "$tmp/raw"
)

# Copies of dup_tokens or more in product code. The key is the pair of
# directories, so a new copy raises the count of its pair.
find_dup() (
  product_files "$1" > "$tmp/files" && cd "$1" || exit 1
  go_heavy 120 run "$dupl" -files -plumbing -t "$dup_tokens" < "$tmp/files" > "$tmp/raw" 2> "$tmp/log" ||
    { cat "$tmp/log" >&2; exit 1; }
  # The tool logs a file that it cannot read, with the date, and goes on.
  sed -nE 's|^[0-9/]+ [0-9:]+ ||p' "$tmp/log" > "$tmp/skipped"
  while read -r line; do not_checked "$line"; done < "$tmp/skipped"
  sed 's/: duplicate of /\t/' "$tmp/raw" | awk -F'\t' '
    { a = $1; b = $2; if (b < a) { t = a; a = b; b = t } }
    !seen[a, b]++ {
      da = a; sub(/\/[^\/]*$/, "", da); db = b; sub(/\/[^\/]*$/, "", db)
      print da "|" db "\t0\t" a " = " b
    }'
)

# Product functions with a body over long_lines. Test functions are left
# out: a long table of cases is not a long function.
find_long() (
  # Named files, because with ./... the tool leaves out other systems' files.
  product_files "$1" > "$tmp/files" && cd "$1" || exit 1
  [ -s "$tmp/files" ] || exit 0
  mapfile -t files < "$tmp/files"
  printf '[rule.function-length]\narguments = [0, %d]\n' "$long_lines" > "$tmp/revive.toml"
  go_heavy 120 run "$revive" -config "$tmp/revive.toml" -formatter json "${files[@]}" > "$tmp/raw" || exit 1
  jq -r '(. // [])[].Failure | select(startswith("invalid file "))' "$tmp/raw" > "$tmp/skipped" || exit 1
  while read -r line; do not_checked "${line#invalid file }"; done < "$tmp/skipped"
  jq -r '(. // [])[] | select(.Failure | startswith("invalid file ") | not) | [.Position.Start.Filename, .Position.Start.Line, (.Failure | sub(".*got "; ""))] | @tsv' "$tmp/raw" > "$tmp/tsv" || exit 1
  while IFS=$'\t' read -r file line size; do
    name=$(sed -n "${line}p" "$file" | sed -E 's/^func (\([^)]*\) )?([[:alnum:]_]+).*/\1\2/')
    printf '%s|%s\t%d\t%s:%d %s: %d lines\n' "$(dirname "$file")" "$name" "$size" "$file" "$line" "$name" "$size"
  done < "$tmp/tsv" | sort -t "$(printf '\t')" -k2,2nr
)

# new_lines CHECK REGEX PATHSPEC...: added lines that match, less the same
# lines removed elsewhere, so a moved line stays quiet. Text only: it does
# not parse the code.
new_lines() {
  local check=$1; shift
  if ! changes -U0 "$from" -- "${@:2}" > "$tmp/diff" 2> "$tmp/err"; then
    did_not_run "$check" "$tmp/err"; return
  fi
  if ! RE=$1 awk '
    /^diff --git / { header = 1; next }
    header && /^\+\+\+ / { file = substr($0, 7); next }
    /^@@ / { header = 0; at = $3; sub(/^\+/, "", at); sub(/,.*/, "", at); next }
    header { next }
    {
      sign = substr($0, 1, 1); text = substr($0, 2); gsub(/^[ \t]+|[ \t]+$/, "", text)
      hit = text ~ ENVIRON["RE"]
    }
    sign == "-" && hit { gone[text]++ }
    sign == "+" { if (hit) { n++; t[n] = text; w[n] = file ":" at }; at++ }
    END { for (i = 1; i <= n; i++) if (gone[t[i]]-- <= 0) print w[i] " " substr(t[i], 1, 120) }
  ' "$tmp/diff" > "$tmp/new.txt" 2> "$tmp/err"; then
    did_not_run "$check" "$tmp/err"; return
  fi
  local word=new; [ -z "$all" ] || word='in total'
  say "$check" "$(wc -l < "$tmp/new.txt") $word" "$tmp/new.txt"
}

check_race() {
  # Packages whose code starts goroutines or takes locks. Test files count:
  # a test that calls the product from several goroutines can show a race.
  git grep --untracked -lE '^[[:space:]]*go (func\b|[[:alnum:]_.]+\()|"sync(/atomic)?"' -- '*.go' |
    xargs -r -n1 dirname | sort -u > "$tmp/concurrent"
  local pkgs=() dir dep hit code whole
  while read -r dir; do
    hit=$all
    if [ -z "$hit" ]; then
      if grep -qxE 'go\.(mod|sum)' "$tmp/changed"; then hit=1
      else
        # A change counts when it is below a package this one is built from.
        if ! go_heavy 60 list -deps -test -f '{{if not .Standard}}{{.Dir}}{{end}}' "./$dir" > "$tmp/deps" 2> "$tmp/err"; then
          did_not_run race "$tmp/err"; return
        fi
        while read -r dep; do
          case $dep in "$root"/*) ;; *) continue ;; esac
          if awk -v p="${dep#"$root"/}/" 'index($0, p) == 1 { f = 1 } END { exit !f }' "$tmp/changed"; then hit=1; break; fi
        done < "$tmp/deps"
      fi
    fi
    [ -z "$hit" ] || pkgs+=("./$dir")
  done < "$tmp/concurrent"
  if [ ${#pkgs[@]} -eq 0 ]; then
    say race "skipped, no concurrent package is affected"
    return
  fi

  # The detector waits a second at each process exit by default. Tests that
  # look for leftover processes fail on that wait, and it adds up.
  # log_path also catches a race in a process that a test started.
  mkdir "$tmp/race"
  GORACE="atexit_sleep_ms=0 log_path=$tmp/race/log" \
    go_heavy 720 test -race -short -count=1 -timeout 10m -skip "$race_skip" "${pkgs[@]}" > "$tmp/out" 2> "$tmp/err"
  code=$?
  # One line for each pair of places in this repository.
  cat "$tmp/race"/* 2>/dev/null | awk -v root="$root/" '
    function done() { if (n) print "data race: " (p[1] ? p[1] : "outside this repository") " and " (p[2] ? p[2] : "outside this repository"); n = 0; p[1] = p[2] = "" }
    /^WARNING: DATA RACE/ { done(); next }
    /^(Previous )?([Aa]tomic )?([Rr]ead|[Ww]rite) (at|of) / { n++; want = 1; next }
    /^$/ || /^Goroutine/ { want = 0; next }
    want && (i = index($0, root)) { s = substr($0, i + length(root)); sub(/ .*/, "", s); p[n] = s; want = 0 }
    END { done() }' | sort -u > "$tmp/new.txt"
  # Tests that failed without a race report: often a time limit that the
  # slower build misses. Then each package is judged by its own lines: its
  # tests ran to the end when go test says ok, or when the test binary itself
  # said FAIL. After PASS it can still end with an error: 66 is a race. go
  # test shows that number only when it runs a single package.
  : > "$tmp/failed"; : > "$tmp/gaps"
  whole=$(awk -F'\t' -v mod="$(sed -n 's/^module //p' go.mod)/" -v want="${pkgs[*]#./}" \
    -v failed="$tmp/failed" -v gaps="$tmp/gaps" '
    function done() { if (t != "" && !raced) print "no race, but fails with the detector on: " t > failed; t = "" }
    /^--- FAIL: / { done(); split($0, f, " "); t = f[3]; raced = 0; last = $0; next }
    /race detected during execution of test/ { raced = 1 }
    /^[^ \t]/ { done() }
    /^(PASS|FAIL)$/ { end = $0 }
    /^(panic|fatal error): / && why == "" { why = $0; end = "" }
    /^(ok  |FAIL|[?]   )\t/ {
      pkg = $2; sub(/ .*/, "", pkg)
      if (index(pkg, mod) == 1) pkg = substr(pkg, length(mod) + 1)
      result[pkg] = 1
      if (/\[no test/) print pkg ": no test ran" > gaps
      else if ($1 == "ok  " || end == "FAIL" || (end == "PASS" && last == "exit status 66")) whole++
      else if (end == "PASS") print pkg ": its tests passed, and then it ended with an error" > gaps
      else {
        if (/\[[a-z]+ failed\]$/) { why = $0; sub(/.*\[/, "", why); sub(/\]$/, "", why) }
        print pkg ": did not run to the end (" (why != "" ? why : last) ")" > gaps
      }
      end = why = ""
    }
    { last = $0 }
    END {
      done()
      n = split(want, w, " ")
      for (i = 1; i <= n; i++) if (!(w[i] in result)) print w[i] ": the run ended before its result" > gaps
      print whole + 0
    }' "$tmp/out")
  sort -u "$tmp/failed" >> "$tmp/new.txt"
  # Partial results are still printed, with what is missing.
  if [ $code -ne 0 ] && [ ! -s "$tmp/new.txt" ] && { [ "${whole:-0}" -eq 0 ] || [ ! -s "$tmp/gaps" ]; }; then
    cat "$tmp/err" "$tmp/out" > "$tmp/both"
    did_not_run race "$tmp/both"
    return
  fi
  while read -r line; do not_checked "$line"; done < "$tmp/gaps"
  say race "$(wc -l < "$tmp/new.txt") found, in ${pkgs[*]#./}, not compared with the base" "$tmp/new.txt"
}

check_imports() {
  local os host code tests broken ran=''
  # Built for this system first: go run would build the tool for the system
  # that is being checked.
  if ! { GOBIN=$tmp/bin go_heavy 120 install "$depguard" && host=$(go_heavy 60 env GOOS) && list_builds "$root"; } > "$tmp/out" 2>&1; then
    did_not_run imports "$tmp/out"; return
  fi
  : > "$tmp/found"; : > "$tmp/log"
  for os in "${systems[@]}"; do
    # Some tests build only here, so elsewhere the tool gets product code only.
    tests=false; [ "$os" != "$host" ] || tests=true
    # The tool ends with an error both for findings and for its own failures.
    code=0
    GOOS=$os CGO_ENABLED=0 heavy 180 "$tmp/bin/depguard" -test=$tests ./... > "$tmp/out" 2>&1 || code=$?
    cat "$tmp/out" >> "$tmp/log"
    sed -n "s|^$root/||; s/^\([^ ]*\.go:[0-9]*\):[0-9]*: import /\1 /p" "$tmp/out" > "$tmp/here"
    cat "$tmp/here" >> "$tmp/found"
    if grep -q 'analysis skipped due to errors' "$tmp/out"; then
      ran=1
      broken=$(sed -nE 's/^-: # ([^ ]+).*/\1/p' "$tmp/out" | sort -u | paste -sd ' ')
      not_checked "for $os: ${broken:-some packages} and all that import them, because of errors in the code"
    elif [ $code -eq 0 ] || { [ $code -lt 124 ] && [ -s "$tmp/here" ]; }; then ran=1
    else not_checked "for $os: the tool ended with code $code"; fi
  done
  if [ -z "$ran" ] && [ ! -s "$tmp/found" ]; then did_not_run imports "$tmp/log"; return; fi
  sort -u "$tmp/found" > "$tmp/new.txt"
  say imports "$(wc -l < "$tmp/new.txt") against the rules in .depguard.yml, not compared with the base" "$tmp/new.txt"
}

# The proofs hold the machine's lock themselves and pass another one.
exec 9>> "${GO_HEAVY_LOCK:-/tmp/go-heavy.lock}" || cannot_start "no Go lock"
for c in "${checks[@]}"; do
  case $c in skips | suppress) ;; *) flock 9 ;; esac
  began=$SECONDS
  : > "$tmp/unseen"
  case $c in
    race) check_race ;;
    dead) compare "dead code" find_dead ;;
    dup) compare "duplicates of $dup_tokens tokens or more" find_dup ;;
    long) compare "functions over $long_lines lines" find_long ;;
    # Any line but a comment line.
    skips) new_lines "skipped tests" '^([^/]|/[^/]).*[.]Skip(f|Now)?[(]' '*.go' ;;
    # The brackets keep this line and its like from matching themselves.
    suppress) new_lines "lint suppressions" '//[ \t]*[n]olint|//[l]int:(file-)?ignore|//[e]xhaustive:ignore|//[ \t]*[r]evive:disable|#[n]osec|shellcheck [d]isable=' ':!*.md' ;;
    imports) check_imports ;;
    edges) compare "imports between packages" find_edges ;;
  esac
  flock -u 9
done
finish
