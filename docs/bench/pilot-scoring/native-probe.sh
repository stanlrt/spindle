#!/usr/bin/env bash
# Informational only: does each arm's own design (exclusive + env) serialise, release on supervisor kill, and inject env?
set -uo pipefail
label=$1; SP=$(ls -d /tmp/accept-$label-*/bin/spindle | head -1)
T=$(mktemp -d /tmp/native-$label-XXXX)
export HOME=$T/home XDG_CONFIG_HOME=$T/home/.config XDG_STATE_HOME=$T/home/.local/state
unset GOMAXPROCS GOFLAGS
mkdir -p $XDG_CONFIG_HOME/spindle; git config --global user.name b; git config --global user.email b@x.invalid
R=$T/repo; mkdir -p $R; (cd $R && git init -q && echo hi > README.md && git add . && git commit -qm i)
sp() { (cd $R && $SP "$@"); }
jid() { awk '/^job /{print $2; exit}'; }
printf '[machine.heavy]\nexclusive = ["go-heavy"]\nenv = { GOMAXPROCS = "3", GOFLAGS = "-p=3" }\n' > $XDG_CONFIG_HOME/spindle/config.toml
t0=$(date +%s.%N); a=$(sp run --heavy -- sleep 2 | jid); b=$(sp run --heavy -- sleep 2 | jid); sleep 0.7; q=$(sp jobs | grep -i queued | head -1); sp wait $a $b >/dev/null; t1=$(date +%s.%N)
echo "$label serialise: wall=$(python3 -c "print(round($t1-$t0,2))")s queued-line: $q"
a=$(sp run --heavy -- sleep 30 | jid); sleep 1; b=$(sp run --heavy -- sh -c "date +%s.%N > $T/b; sleep 1" | jid); sleep 1.5
jf=$(find $R/.spindle /tmp/spindle-$(id -u) -name "$a.json" 2>/dev/null | head -1)
spid=$(python3 -c "import json;print(json.load(open('$jf'))['supervisor_pid'])"); cpid=$(python3 -c "import json;print(json.load(open('$jf'))['pid'])")
[ -e $T/b ] && echo "$label kill: b started before kill" ; tk=$(date +%s.%N); kill -9 $spid
for i in $(seq 100); do [ -e $T/b ] && break; sleep 0.1; done
if [ -e $T/b ]; then echo "$label kill-release: queued started $(python3 -c "print(round($(cat $T/b)-$tk,2))")s after supervisor kill -9"; else echo "$label kill-release: queued job not started within 10s"; fi
kill -0 $cpid 2>/dev/null && { echo "$label   child of killed job still alive"; kill $cpid; }
sp wait $b >/dev/null 2>&1
j=$(cd $R && GOMAXPROCS=7 $SP run --heavy -- sh -c 'echo G=$GOMAXPROCS F=$GOFLAGS S=${SPINDLE_CPUS:-unset}' | jid); sp wait $j >/dev/null; echo "$label env (caller GOMAXPROCS=7): $(sp logs $j | grep G=)"
