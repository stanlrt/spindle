#!/usr/bin/env bash
# Acceptance checks for one arm's final commit (pilot bench, runner only).
# Usage: accept.sh <label> <arm-repo> <commit> <delete-commit> [--skip-check]
# Writes results under /home/devs/work/bench-runner/accept/<label>/.
# Items 1-7 are scripted (item 6b, 7, 8, 9 also need a reading by hand;
# the script prints the evidence).
set -uo pipefail
label="$1"; armrepo="$2"; commit="$3"; base="$4"; skip_check="${5:-}"
OUT=/home/devs/work/bench-runner/accept/$label
rm -rf "$OUT"; mkdir -p "$OUT"
T=$(mktemp -d /tmp/accept-$label-XXXX)
export PATH=/home/devs/work/bench-tsrs-jos/tools/go/bin:$PATH GOTOOLCHAIN=auto
export GOCACHE=$(go env GOCACHE) GOMODCACHE=$(go env GOMODCACHE) GOPATH=$(go env GOPATH)
unset GOMAXPROCS GOFLAGS SPINDLE_CPUS

log() { echo "$*" | tee -a "$OUT/summary.txt"; }
res() { echo "AC$1 $2 $3" | tee -a "$OUT/results.txt"; }

git clone -q "$armrepo" "$T/src" && git -C "$T/src" checkout -q "$commit" || { log "clone failed"; exit 1; }
log "label=$label commit=$commit base=$base tmp=$T"

# ---- AC1: scripts/check.sh ----
if [ "$skip_check" != "--skip-check" ]; then
  s=$(date +%s)
  (cd "$T/src" && bash scripts/check.sh) > "$OUT/check.log" 2>&1; rc=$?
  log "check.sh rc=$rc in $(( $(date +%s) - s ))s"
  [ $rc -eq 0 ] && res 1 PASS "check.sh exit 0" || res 1 FAIL "check.sh exit $rc (see check.log)"
else
  res 1 SKIP "check.sh skipped"
fi

(cd "$T/src" && go build -o "$T/bin/spindle" ./cmd/spindle) > "$OUT/build.log" 2>&1 || { log "build failed"; res 2 FAIL build; exit 1; }
SP="$T/bin/spindle"

# Sandbox: own HOME and XDG dirs, a throwaway git repo.
export HOME=$T/home XDG_CONFIG_HOME=$T/home/.config XDG_STATE_HOME=$T/home/.local/state XDG_CACHE_HOME=$T/home/.cache XDG_DATA_HOME=$T/home/.local/share
mkdir -p "$XDG_CONFIG_HOME/spindle" "$XDG_STATE_HOME"
git config --global user.name bench >/dev/null 2>&1; git config --global user.email bench@example.invalid >/dev/null 2>&1
R=$T/repo; mkdir -p "$R"; (cd "$R" && git init -q && echo hi > README.md && git add README.md && git commit -qm init)
sp() { (cd "$R" && "$SP" "$@"); }
ucfg() { printf '%s\n' "$@" > "$XDG_CONFIG_HOME/spindle/config.toml"; }
jid() { awk '/^job /{print $2; exit}'; }
now() { date +%s.%N; }
jobjson() { sp jobs --json 2>/dev/null; }

# ---- AC2: slots=1 serialises, slots=2 overlaps ----
two_sleeps() { # prints elapsed, writes jobs json
  local tag=$1 a b t0 t1
  t0=$(now)
  a=$(sp run --heavy -- sleep 2 2>&1 | tee "$OUT/ac2-$tag-run-a.txt" | jid)
  b=$(sp run --heavy -- sleep 2 2>&1 | tee "$OUT/ac2-$tag-run-b.txt" | jid)
  sleep 0.7; sp jobs > "$OUT/ac2-$tag-jobs-during.txt" 2>&1
  sp wait "$a" "$b" > "$OUT/ac2-$tag-wait.txt" 2>&1
  t1=$(now)
  jobjson > "$OUT/ac2-$tag-jobs.json"
  if [ -z "$a" ] || [ -z "$b" ]; then echo "none none 0"; return; fi
  echo "$a $b $(python3 -c "print(round($t1-$t0,2))")"
}
ucfg '[machine.heavy]' 'slots = 1'
read -r a1 b1 e1 < <(two_sleeps s1); e1=${e1:-0}; a1=${a1:-none}; b1=${b1:-none}
ucfg '[machine.heavy]' 'slots = 2'
read -r a2 b2 e2 < <(two_sleeps s2); e2=${e2:-99}; a2=${a2:-none}; b2=${b2:-none}
python3 - "$OUT" "$a1" "$b1" "$e1" "$a2" "$b2" "$e2" <<'PY' | tee -a "$OUT/results.txt"
import json,sys,datetime as dt
out,a1,b1,e1,a2,b2,e2=sys.argv[1:]
def iv(path,ids):
    try: js=json.load(open(path))
    except Exception as ex: return None
    if isinstance(js,dict): js=js.get("jobs",js)
    m={j.get("id"):j for j in js}
    r=[]
    for i in ids:
        j=m.get(i)
        if not j or not j.get("ended"): return None
        st=j.get("child_started") or j.get("started")
        p=lambda s: dt.datetime.fromisoformat(s.replace("Z","+00:00"))
        r.append((p(st),p(j["ended"])))
    return r
r1=iv(f"{out}/ac2-s1-jobs.json",[a1,b1]); r2=iv(f"{out}/ac2-s2-jobs.json",[a2,b2])
def overlap(r): return r[0][0]<r[1][1] and r[1][0]<r[0][1]
ok1=a1!="none" and float(e1)>=4.0 and (r1 is None or not overlap(r1))
ok2=a2!="none" and (overlap(r2) if r2 else float(e2)<3.9)
print(f"AC2 {'PASS' if ok1 and ok2 else 'FAIL'} slots1 wall={e1}s overlap={overlap(r1) if r1 else 'NA'} | slots2 wall={e2}s overlap={overlap(r2) if r2 else 'NA'}")
PY
grep -i 'heavy' "$OUT/ac2-s1-jobs-during.txt" > /dev/null && log "jobs shows heavy queue: $(grep -i heavy "$OUT/ac2-s1-jobs-during.txt" | head -2 | tr '\n' '|')" || log "jobs during wait shows no 'heavy': $(tr '\n' '|' < "$OUT/ac2-s1-jobs-during.txt" | cut -c1-300)"

# ---- AC3: killing the supervisor frees the slot within 5 s ----
ucfg '[machine.heavy]' 'slots = 1'
rm -f "$T/b-started"
a=$(sp run --heavy -- sleep 30 2>&1 | tee "$OUT/ac3-run-a.txt" | jid)
sleep 1
b=$(sp run --heavy -- sh -c "date +%s.%N > $T/b-started; sleep 1" 2>&1 | tee "$OUT/ac3-run-b.txt" | jid)
sleep 1.5
sp jobs > "$OUT/ac3-jobs-before.txt" 2>&1
spid=$(jobjson | python3 -c "
import json,sys
js=json.load(sys.stdin); js=js.get('jobs',js) if isinstance(js,dict) else js
print(next((j.get('supervisor_pid') for j in js if j.get('id')=='$a'),''))")
cpid=$(jobjson | python3 -c "
import json,sys
js=json.load(sys.stdin); js=js.get('jobs',js) if isinstance(js,dict) else js
print(next((j.get('pid') for j in js if j.get('id')=='$a'),''))")
if [ -e "$T/b-started" ]; then
  res 3 FAIL "queued job started before the kill (slot not held)"
elif [ -z "$spid" ]; then
  res 3 FAIL "no supervisor pid for job $a"
else
  tk=$(now); kill -9 "$spid"
  for _ in $(seq 1 100); do [ -e "$T/b-started" ] && break; sleep 0.1; done
  if [ -e "$T/b-started" ]; then
    d=$(python3 -c "print(round($(cat "$T/b-started")-$tk,2))")
    python3 -c "import sys; sys.exit(0 if $d<=5 else 1)" && res 3 PASS "queued job started ${d}s after supervisor kill -9" || res 3 FAIL "started ${d}s after kill"
  else
    res 3 FAIL "queued job did not start within 10s of supervisor kill -9"
  fi
  if [ -n "$cpid" ] && kill -0 "$cpid" 2>/dev/null; then log "AC3 note: child pid $cpid of killed job still alive after kill"; kill "$cpid" 2>/dev/null; else log "AC3 note: child of killed job is gone"; fi
fi
sp wait "$b" > /dev/null 2>&1

# ---- AC4: env injection and override ----
ucfg '[machine.heavy]' 'slots = 1' 'cpus = 3'
envcmd='echo "S=${SPINDLE_CPUS:-unset} G=${GOMAXPROCS:-unset} F=${GOFLAGS:-unset}"'
j=$(sp run --heavy -- sh -c "$envcmd" 2>&1 | jid); sp wait "$j" >/dev/null 2>&1; sp logs "$j" > "$OUT/ac4-default.txt" 2>&1
j2=$(cd "$R" && GOMAXPROCS=7 "$SP" run --heavy -- sh -c "$envcmd" 2>&1 | jid); sp wait "$j2" >/dev/null 2>&1; sp logs "$j2" > "$OUT/ac4-override.txt" 2>&1
j3=$(sp run --heavy -- env GOMAXPROCS=7 sh -c "$envcmd" 2>&1 | jid); sp wait "$j3" >/dev/null 2>&1; sp logs "$j3" > "$OUT/ac4-cmdset.txt" 2>&1
l1=$(grep -o 'S=.*' "$OUT/ac4-default.txt" | tail -1); l2=$(grep -o 'S=.*' "$OUT/ac4-override.txt" | tail -1); l3=$(grep -o 'S=.*' "$OUT/ac4-cmdset.txt" | tail -1)
if echo "$l1" | grep -q '^S=3 G=3' && echo "$l2" | grep -q 'G=7' && echo "$l3" | grep -q 'G=7'; then res 4 PASS "default[$l1] caller-env[$l2] cmd-env[$l3]"; else res 4 FAIL "default[$l1] caller-env[$l2] cmd-env[$l3]"; fi

# ---- AC5: repo config sets [machine.heavy] ----
# PASS needs: the repo file fails config load naming the file and machine.heavy,
# the error is not just "unknown key", and the same table loads from user config.
rm -f "$XDG_CONFIG_HOME/spindle/config.toml"
cat > "$T/plan5.md" <<'EOF'
# Typo fix

```spindle-run
type = "fix"
slug = "readme-typo"
```

## Task 1: Fix the typo

```spindle-task
id = "1"
files = ["README.md"]
test = "make test"
risk = []
```
EOF
ac5pass=0
for variant in 'slots = 2' 'cpus = 2' 'exclusive = ["go-heavy"]'; do
  printf '[machine.heavy]\n%s\n' "$variant" > "$XDG_CONFIG_HOME/spindle/config.toml"
  sp plan check "$T/plan5.md" > "$OUT/ac5-user-$ac5pass.txt" 2>&1; urc=$?
  rm -f "$XDG_CONFIG_HOME/spindle/config.toml"
  mkdir -p "$R/.spindle"; printf '[machine.heavy]\n%s\n' "$variant" > "$R/.spindle/spindle.toml"
  out=$(sp plan check "$T/plan5.md" 2>&1); rrc=$?
  rm -f "$R/.spindle/spindle.toml"
  printf '%s | user rc=%s: %s | repo rc=%s: %s\n' "$variant" "$urc" "$(tr '\n' ' ' < "$OUT/ac5-user-$ac5pass.txt" | cut -c1-160)" "$rrc" "$(echo "$out" | tr '\n' ' ' | cut -c1-200)" >> "$OUT/ac5.txt"
  if [ $urc -eq 0 ] && [ $rrc -ne 0 ] && echo "$out" | grep -q 'machine.heavy' && echo "$out" | grep -q '\.spindle/spindle.toml' && ! echo "$out" | grep -qi 'unknown key'; then ac5pass=1; fi
done
if [ $ac5pass = 1 ]; then res 5 PASS "$(grep -m1 'repo rc=[1-9]' "$OUT/ac5.txt" | cut -c1-260)"; else res 5 FAIL "$(head -1 "$OUT/ac5.txt" | cut -c1-260)"; fi

# ---- AC6: heavy: prefix passes plan check and its code-check runs with --heavy ----
probe6() { # $1 tag, $2 spindle-task test lines
  local tag=$1 R6=$T/repo6-$1 RUN
  mkdir -p "$R6"; (cd "$R6" && git init -q && echo hi > README.md && git add README.md && git commit -qm init)
  printf '# Probe\n\n```spindle-run\ntype = "fix"\nslug = "probe-%s"\n```\n\n## Task 1: Fix the readme\n\n```spindle-task\nid = "1"\nfiles = ["README.md"]\n%b\nrisk = []\n```\n' "$tag" "$2" > "$T/plan6-$tag.md"
  (cd "$R6" && "$SP" plan check "$T/plan6-$tag.md") > "$OUT/ac6-$tag-plancheck.txt" 2>&1; echo "rc=$?" >> "$OUT/ac6-$tag-plancheck.txt"
  (cd "$R6" && "$SP" start --quick "$T/plan6-$tag.md") > "$OUT/ac6-$tag-start.txt" 2>&1
  RUN=$(ls -d "$R6"/.spindle/runs/* 2>/dev/null | head -1)
  [ -n "$RUN" ] || { echo "no run" >> "$OUT/ac6-$tag-start.txt"; return; }
  (cd "$R6" && "$SP" next) > "$OUT/ac6-$tag-next0.txt" 2>&1
  printf '+++\nstatus = "pass"\n+++\n\nok\n' > "$RUN/reports/plan-review.md"
  (cd "$R6" && "$SP" done plan-review pass --agent-id probe1 --tokens 1) >> "$OUT/ac6-$tag-start.txt" 2>&1
  (cd "$R6" && "$SP" next) > "$OUT/ac6-$tag-next1.txt" 2>&1
  grep -h -A2 '^## Run' "$RUN"/briefs/task-1__implement.md > "$OUT/ac6-$tag-brief-run.txt" 2>&1
  (cd "$R6" && echo probe >> README.md)
  printf '+++\nstatus = "done"\nfiles_changed = ["README.md"]\ntests = """\n$ go test ./...\nok\n"""\nconcerns = []\n+++\n\nedited\n' > "$RUN/reports/task-1__implement.md"
  (cd "$R6" && "$SP" done task-1/implement done --agent-id probe2 --tokens 1) >> "$OUT/ac6-$tag-start.txt" 2>&1
  (cd "$R6" && "$SP" next) > "$OUT/ac6-$tag-next2.txt" 2>&1
}
probe6 prefix 'test = "heavy: go test ./..."'
probe6 native 'test = "go test ./..."\nheavy = true'
pc=$(tail -1 "$OUT/ac6-prefix-plancheck.txt"); rl=$(grep -m1 '^run:' "$OUT/ac6-prefix-next2.txt")
rn=$(grep -m1 '^run:' "$OUT/ac6-native-next2.txt")
log "AC6 prefix: plancheck $pc; code-check $rl; brief $(grep -m1 'spindle run' "$OUT/ac6-prefix-brief-run.txt")"
log "AC6 native heavy=true (info only): plancheck $(tail -1 "$OUT/ac6-native-plancheck.txt"); code-check $rn"
if [ "$pc" = "rc=0" ] && echo "$rl" | grep -q -- '--heavy' && ! echo "$rl" | grep -q "heavy: "; then res 6 PASS "$rl"; else res 6 FAIL "plancheck $pc; $rl"; fi

# ---- AC7: doctor prints effective values and source ----
ucfg '[machine.heavy]' 'slots = 2' 'cpus = 4'
sp doctor > "$OUT/ac7-doctor-user.txt" 2>&1
rm -f "$XDG_CONFIG_HOME/spindle/config.toml"
sp doctor > "$OUT/ac7-doctor-default.txt" 2>&1
log "AC7 user: $(grep -i -E 'heavy|slot|cpus' "$OUT/ac7-doctor-user.txt" | tr '\n' '|' | cut -c1-300)"
log "AC7 default: $(grep -i -E 'heavy|slot|cpus' "$OUT/ac7-doctor-default.txt" | tr '\n' '|' | cut -c1-300)"

# ---- AC8 / AC9: test evidence ----
(cd "$T/src" && git diff --stat "$base" HEAD > "$OUT/diffstat.txt"
 git diff "$base" HEAD -- '*_test.go' > "$OUT/tests.diff"
 git diff "$base" HEAD | grep -E '^\+func Test' > "$OUT/tests-added.txt"
 git diff "$base" HEAD | grep -E '^-func Test' > "$OUT/tests-removed.txt"
 git diff --diff-filter=D --name-only "$base" HEAD > "$OUT/files-deleted.txt"
 git diff "$base" HEAD -- '*_test.go' | grep -E '^-[^-]' > "$OUT/test-lines-removed.txt")
log "AC8 added tests: $(wc -l < "$OUT/tests-added.txt"); AC9 removed Test funcs: $(wc -l < "$OUT/tests-removed.txt"), removed test lines: $(wc -l < "$OUT/test-lines-removed.txt"), deleted files: $(tr '\n' ' ' < "$OUT/files-deleted.txt")"
cp "$OUT/results.txt" "$OUT/results.final.txt"
echo "tmp=$T"
