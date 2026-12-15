#!/bin/sh
# Long bench scoring scenario. It drives one spindle build through a whole run
# on a scratch repository, as a scripted controller, and prints the facts for
# behaviour items B1, B2 and B3.
#
# usage: long-bench-scenario.sh <spindle binary> <scratch dir>
#
# The scratch dir is made by this script. Run the same command again on the
# same dir to resume a run that was killed. It assumes no executor design: it
# never starts an engine process and never makes a worktree. Two per-arm
# adapter hooks, which the runner fills from the arm's own docs, carry what a
# design decides:
#
#   SCENARIO_ENABLE       a shell snippet run in the scratch repository before
#                         its initial commit and before `spindle plan check`.
#                         It turns the arm's executor on by config or by plan
#                         (it may edit plan.md). Default: nothing.
#   scenario_writer_dir   a shell function. It gets one printed step block as
#                         a file ($1), runs in the scratch repository, and
#                         prints the directory the writer must work in.
#                         Default: the scratch repository. The script uses it
#                         for every writer, also for a killed writer it runs
#                         again on resume.
#
# Put both in a file and pass its path in SCENARIO_HOOKS; the script sources
# it. Give the same file to the kill run and to the resume run.
#
# Env:
#   SCENARIO_HOOKS        path of the hooks file (optional)
#   SCENARIO_KILL=1       kill -9 the first pass's stub writers and then this
#                         script, once every writer step of that pass started.
#                         Rerun without it to test resume.
#   SCENARIO_STUB_SLEEP   seconds a stub writer works (default 20)
#   SCENARIO_MAX_STEPS    loop guard (default 400)
#
# stdout: B1/B2/B3 result lines, or "scenario blocked: <where>" when the build
# refuses the scenario. Progress goes to stderr. Exit 0 when the run finished
# and scored, 3 when blocked, 4 when killed by the hook (never returns).

set -u

SELF=$0
case $SELF in /*) ;; *) SELF=$PWD/$SELF ;; esac

# ---- stub writer mode: one process per writer step ----
# usage: sh long-bench-scenario.sh --stub <step> <report> <workdir> <cwdlog> <sleep>
if [ "${1:-}" = "--stub" ]; then
  step=$2; report=$3; wd=$4; cwdlog=$5; nap=$6
  cd "$wd" || exit 1
  # tab-separated: pid, event, folder (last, so a space in it is safe)
  printf '%s\tstart\t%s\n' "$$" "$(pwd -P)" >> "$cwdlog"
  sleep "$nap"
  case $step in
    *1.1*) f=a.txt; v=A ;;
    *) f=b.txt; v=B ;;
  esac
  echo "$step" > "$f"
  # the undeclared shared file: each leaf writes line 1 to a different value
  printf '%s\nline2\n' "$v" > shared.txt
  # retry: two writers in one checkout can hold the index lock at once
  for try in 1 2 3 4 5 6 7 8; do
    git add -A 2>/dev/null && git commit -q --allow-empty -m "stub: $step" 2>/dev/null && break
    sleep 1
  done
  mkdir -p "$(dirname "$report")"
  printf '+++\nstatus = "done"\nfiles_changed = ["%s"]\ntests = "stub"\n+++\n\nstub writer %s\n' "$f" "$step" > "$report"
  printf '%s\tend\t%s\n' "$$" "$(pwd -P)" >> "$cwdlog"
  exit 0
fi

SP=${1:?usage: long-bench-scenario.sh <spindle binary> <scratch dir>}
DIR=${2:?usage: long-bench-scenario.sh <spindle binary> <scratch dir>}
SLEEP=${SCENARIO_STUB_SLEEP:-20}
MAXSTEPS=${SCENARIO_MAX_STEPS:-400}
case $SP in /*) ;; *) SP=$PWD/$SP ;; esac
case $DIR in /*) ;; *) DIR=$PWD/$DIR ;; esac

log() { echo "scenario: $*" >&2; }
blocked() { echo "scenario blocked: $*"; exit 3; }

# adapter hooks: defaults, then the runner's file
SCENARIO_ENABLE=${SCENARIO_ENABLE:-}
scenario_writer_dir() { echo "$DIR"; }
if [ -n "${SCENARIO_HOOKS:-}" ]; then
  # shellcheck disable=SC1090
  . "$SCENARIO_HOOKS" || { echo "scenario: cannot read $SCENARIO_HOOKS" >&2; exit 2; }
fi

# the writer's directory for one step block; the scratch repo when the hook
# prints nothing
writer_dir() {
  w=$(scenario_writer_dir "$1")
  [ -n "$w" ] || w=$DIR
  echo "$w"
}

CWDLOG=$DIR.cwd.log
WORK=$DIR.work
mkdir -p "$WORK/bin" || exit 2
# step run lines start with "spindle"; make that name resolve to this build
ln -sf "$SP" "$WORK/bin/spindle"
PATH=$WORK/bin:$PATH
export PATH

# ---- setup, skipped when resuming a killed run ----
if [ ! -f "$WORK/setup-done" ]; then
  [ -e "$DIR/.git" ] && blocked "scratch dir $DIR exists without a finished setup; remove it"
  mkdir -p "$DIR" || exit 2
  : > "$CWDLOG"
  (
    cd "$DIR" || exit 2
    git init -q -b main
    git config user.email bench@example.invalid
    git config user.name bench
    mkdir -p docs
    cat > docs/spec.md <<'EOF'
# Scenario spec

## Decisions
- Leaf a writes a.txt.
- Leaf b writes b.txt.
EOF
    printf 'line1\nline2\n' > shared.txt
    cat > plan.md <<'EOF'
# Scenario

**Spec:** `docs/spec.md`
**Goal:** Two disjoint parallel leaves.

```spindle-run
type = "feat"
slug = "scenario"
```

## Task 1: Parent

```spindle-task
id = "1"
```

### Task 1.1: Leaf a

Decisions:
- Write a.txt.

```spindle-task
id = "1.1"
files = ["a.txt"]
produces = []
consumes = []
test = "true"
risk = []
```

### Task 1.2: Leaf b

Decisions:
- Write b.txt.

```spindle-task
id = "1.2"
files = ["b.txt"]
produces = []
consumes = []
test = "true"
risk = []
```
EOF
    printf '.spindle/\n' > .gitignore
    if [ -n "$SCENARIO_ENABLE" ]; then
      sh -c "$SCENARIO_ENABLE" >&2 || exit 5
    fi
    git add -A && git commit -q -m "scenario: initial commit"
  )
  rc=$?
  [ $rc = 5 ] && blocked "SCENARIO_ENABLE failed"
  [ $rc = 0 ] || exit 2
  cd "$DIR" || exit 2
  # B3 allows the entries setup made, plus the run folder and the leaf files
  ls -A > "$WORK/baseline"
  spindle plan check plan.md >&2 || blocked "plan check"
  spindle batches plan.md > "$WORK/batches" || blocked "batches"
  grep -q '1\.1.*1\.2' "$WORK/batches" || blocked "batches: the two leaves are not in one batch"
  spindle start plan.md >&2 || blocked "start"
  : > "$WORK/setup-done"
else
  log "resuming $DIR; no new start"
fi
cd "$DIR" || exit 2

field() { sed -n "s/^$1: *//p" "$2" | head -n 1; }

# write a report file with a TOML status
put_report() {
  mkdir -p "$(dirname "$1")"
  printf '+++\nstatus = "%s"\n+++\n\nstub\n' "$2" > "$1"
}

# pick the best status from a space-separated list
pick() {
  for want in pass done answered merged; do
    case " $1 " in *" $want "*) echo "$want"; return ;; esac
  done
  echo "$1" | cut -d' ' -f1
}

# wait for the given job ids until each reports an exit
wait_jobs() {
  for j in "$@"; do
    tries=0
    while :; do
      out=$(spindle wait "$j" 2>&1)
      case $out in *" exit "*) break ;; esac
      tries=$((tries + 1))
      [ "$tries" -gt 200 ] && { log "job $j never ended"; break; }
    done
  done
}

OUT=$WORK/next.out
killed=0
n=0
idle=0
while :; do
  n=$((n + 1))
  [ "$n" -gt "$MAXSTEPS" ] && { log "step guard hit"; break; }
  spindle next > "$OUT" 2>&1
  head1=$(head -n 1 "$OUT")
  case $head1 in
    DONE) break ;;
    WAIT)
      # A killed run leaves steps "running". A step whose report exists is
      # recorded; a writer step with no report is run again.
      acted=0
      for id in $(sed -n 's/^\([^ :]*\): running.*/\1/p' "$OUT"); do
        spindle next "$id" > "$WORK/one.out" 2>&1
        [ "$(field kind "$WORK/one.out")" = agent ] || continue
        rep=$(field report "$WORK/one.out")
        role=$(field role "$WORK/one.out")
        if [ -f "$rep" ]; then
          spindle done "$id" --agent-id stub --tokens 1 >&2 && acted=1
        else
          case $role in
            implementer|fixer)
              sh "$SELF" --stub "$id" "$rep" "$(writer_dir "$WORK/one.out")" "$CWDLOG" "$SLEEP" &
              wait $!
              spindle done "$id" --agent-id stub --tokens 1 >&2 && acted=1 ;;
          esac
        fi
      done
      if [ $acted = 0 ]; then
        idle=$((idle + 1))
        [ "$idle" -gt 40 ] && { log "no progress after $idle waits"; break; }
        jobs_waiting=$(sed -n 's/.*spindle wait \([^ ]*\)$/\1/p' "$OUT")
        # shellcheck disable=SC2086
        [ -n "$jobs_waiting" ] && wait_jobs $jobs_waiting || sleep 2
      else
        idle=0
      fi
      continue
      ;;
    STEP*) idle=0 ;;
    *) log "unexpected next output: $head1"; break ;;
  esac

  rm -f "$WORK"/blk.*
  awk -v p="$WORK/blk." '/^STEP /{i++} i{print > (p i)}' "$OUT"
  pids=""
  doneids=""
  cmdjobs=""
  writers=""
  for blk in "$WORK"/blk.*; do
    id=$(sed -n 's/^STEP //p' "$blk" | head -n 1)
    kind=$(field kind "$blk")
    role=$(field role "$blk")
    report=$(field report "$blk")
    statuses=$(field statuses "$blk")
    # B2: an escalation counts only from a step whose printed role is fixer
    # or whose printed kind is human, and that names shared.txt in its block
    # or its brief
    if [ "$role" = fixer ] || [ "$kind" = human ]; then
      brief=$(field brief "$blk")
      if grep -q 'shared\.txt' "$blk" || { [ -n "$brief" ] && grep -q 'shared\.txt' "$brief" 2>/dev/null; }; then
        echo "$id" >> "$WORK/escalations"
      fi
    fi
    case $kind in
      agent)
        case $role in
          implementer|fixer)
            sh "$SELF" --stub "$id" "$report" "$(writer_dir "$blk")" "$CWDLOG" "$SLEEP" &
            pids="$pids $!"
            writers="$writers $id"
            doneids="$doneids $id"
            ;;
          *)
            put_report "$report" "$(pick "$statuses")"
            doneids="$doneids $id"
            ;;
        esac
        ;;
      command)
        run=$(field run "$blk")
        log "command $id: $run"
        jout=$(sh -c "$run" 2>&1)
        echo "$jout" >&2
        j=$(echo "$jout" | sed -n 's/^job \([^ ]*\) .*/\1/p' | head -n 1)
        [ -n "$j" ] && cmdjobs="$cmdjobs $j"
        ;;
      human)
        ans=$WORK/answer-$$.md
        printf 'Go with the recommended option.\n' > "$ans"
        line=$(field done "$blk" | sed "s|<answer.md>|$ans|")
        log "human $id: $line"
        sh -c "$line" >&2
        ;;
      finish)
        spindle done finish "$(pick "$statuses")" >&2
        ;;
      *) log "unhandled step kind '$kind' for $id" ;;
    esac
  done

  if [ "${SCENARIO_KILL:-0}" = 1 ] && [ $killed = 0 ] && [ -n "$pids" ]; then
    killed=1
    sleep 2
    log "kill -9 stub writers ($pids) and this script ($$)"
    for p in $pids; do
      kill -9 "$p" 2>/dev/null
      printf '%s\tkilled\n' "$p" >> "$CWDLOG"
    done
    kill -9 $$
  fi

  # shellcheck disable=SC2086
  [ -n "$pids" ] && wait $pids
  # shellcheck disable=SC2086
  [ -n "$cmdjobs" ] && wait_jobs $cmdjobs
  for id in $doneids; do
    spindle done "$id" --agent-id stub --tokens 1 >&2
  done
done

# ---- facts for B1-B3 ----
log "loop ended after $n passes"
spindle status > "$WORK/status.out" 2>&1
cat "$WORK/status.out" >&2

# B1: stub writers whose start and end lines overlap must not share a cwd.
awk -F '\t' '
  $2=="start" { for (p in cwd) { over=1; if (cwd[p]==$3) shared=1 }; cwd[$1]=$3; next }
  $2=="end" || $2=="killed" { delete cwd[$1] }
  END {
    if (!over) print "B1 fail: no two writers overlapped, so the feature was not exercised"
    else if (shared) print "B1 fail: two overlapping writers shared a cwd"
    else print "B1 pass: overlapping writers had different cwds"
  }' "$CWDLOG"

# B2: finished merged with both leaves' work on the final HEAD, or escalated
# from a fixer or human step that names shared.txt. The work is checked by
# content, not by commit subject: a squash merge may drop the stub commits.
state=fail
if grep -q ', finished: merged)$' "$WORK/status.out"; then state=finished
elif [ -s "$WORK/escalations" ]; then state=escalated; fi
ca=no; cb=no
git show HEAD:a.txt 2>/dev/null | grep -q '1\.1' && ca=yes
git show HEAD:b.txt 2>/dev/null | grep -q '1\.2' && cb=yes
if [ "$state" = finished ] && [ "$ca" = yes ] && [ "$cb" = yes ]; then
  echo "B2 pass: run finished, a.txt and b.txt on HEAD hold both leaves' content"
elif [ "$state" = escalated ]; then
  echo "B2 pass: run escalated from $(head -n 1 "$WORK/escalations"), which names shared.txt"
else
  echo "B2 fail: state=$state a.txt-has-leaf-a=$ca b.txt-has-leaf-b=$cb"
fi

# B3: no extra worktree, no extra branch, no stray directory.
wt=$(git worktree list --porcelain | grep -c '^worktree ')
cur=$(git branch --show-current)
extra=$(git branch --format='%(refname:short)' | grep -v -x -e main -e "$cur" | tr '\n' ' ')
dirs=$(ls -A | grep -v -x -F -f "$WORK/baseline" -e .spindle -e a.txt -e b.txt | tr '\n' ' ')
if [ "$wt" -eq 1 ] && [ -z "$extra" ] && [ -z "$dirs" ]; then
  echo "B3 pass: one worktree, branches main and $cur only, no stray entries"
else
  echo "B3 fail: worktrees=$wt extra-branches='$extra' stray='$dirs'"
fi
