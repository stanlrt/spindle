#!/usr/bin/env bash
# Runs install.sh with a fake go and a fake spindle. Touches no real config.
set -euo pipefail
repo="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/fakebin" "$tmp/home"
cat > "$tmp/fakebin/go" <<'EOF2'
#!/usr/bin/env bash
echo "go $*" >> "$FAKE_LOG"
if [ "$1" = build ]; then
  out="$3"
  printf '#!/usr/bin/env bash\necho "spindle $*" >> "$FAKE_LOG"\n' > "$out"
  chmod +x "$out"
elif [ "$1" = install ]; then
  echo "gobin ${GOBIN:-}" >> "$FAKE_LOG"
  printf '#!/usr/bin/env bash\necho "spindle $*" >> "$FAKE_LOG"\n' > "$GOBIN/spindle"
  chmod +x "$GOBIN/spindle"
fi
EOF2
chmod +x "$tmp/fakebin/go"
export FAKE_LOG="$tmp/log" HOME="$tmp/home" SPINDLE_GO_LOCK=""
unset GOFLAGS GOMAXPROCS SPINDLE_PREFIX
fake_path="$tmp/fakebin:/usr/bin:/bin"

reset_log() { : > "$FAKE_LOG"; }
need() { # need LINE MSG: fail unless LINE is an exact line of the log
  grep -qxF -- "$1" "$FAKE_LOG" || { echo "FAIL: $2"; cat "$FAKE_LOG"; exit 1; }
}

# 1. Checkout, absolute prefix.
PATH="$fake_path" bash "$repo/install.sh" --prefix "$tmp/bin" --yes > "$tmp/out"
need "go build -o $tmp/bin/spindle ./cmd/spindle" "build line"
need "spindle install --yes --plugin-dir $repo" "install line"
grep -qF "note: add $tmp/bin to PATH" "$tmp/out" || { echo "FAIL: PATH note"; exit 1; }
grep -q 'GOFLAGS\|GOMAXPROCS' "$repo/install.sh" && { echo "FAIL: install.sh sets Go machine flags"; exit 1; }

# 2. Relative prefix is resolved against the caller's cwd, before any build.
reset_log
mkdir -p "$tmp/cwd"
(cd "$tmp/cwd" && PATH="$fake_path" bash "$repo/install.sh" --prefix rel/bin --yes > "$tmp/out2")
[ -x "$tmp/cwd/rel/bin/spindle" ] || { echo "FAIL: relative prefix not created under cwd"; exit 1; }
need "go build -o $tmp/cwd/rel/bin/spindle ./cmd/spindle" "relative build line"
need "spindle install --yes --plugin-dir $repo" "relative install line"

# 3. SPINDLE_PREFIX is used when --prefix is absent.
reset_log
SPINDLE_PREFIX="$tmp/envbin" PATH="$fake_path" bash "$repo/install.sh" --yes > /dev/null
need "go build -o $tmp/envbin/spindle ./cmd/spindle" "SPINDLE_PREFIX build line"

# 4. Dry run: prefix untouched, binary built in a temp dir, --dry-run passed on.
reset_log
PATH="$fake_path" bash "$repo/install.sh" --prefix "$tmp/dry" --dry-run > "$tmp/out4"
[ ! -e "$tmp/dry" ] || { echo "FAIL: dry run touched the prefix"; exit 1; }
grep -q '^go build -o .*/spindle ./cmd/spindle$' "$FAKE_LOG" || { echo "FAIL: dry-run build line"; cat "$FAKE_LOG"; exit 1; }
grep -q "go build -o $tmp/dry/" "$FAKE_LOG" && { echo "FAIL: dry run built into prefix"; exit 1; }
grep -q '^spindle install --dry-run --plugin-dir ' "$FAKE_LOG" || { echo "FAIL: dry-run install line"; cat "$FAKE_LOG"; exit 1; }
grep -q 'note: add' "$tmp/out4" && { echo "FAIL: dry run printed PATH note"; exit 1; }
grep -qxF -- "note: paths above use a temp build; the real install uses $tmp/dry/spindle" "$tmp/out4" || { echo "FAIL: dry-run temp path note"; cat "$tmp/out4"; exit 1; }

# 5. Outside a checkout: go install into the prefix, no --plugin-dir.
reset_log
mkdir -p "$tmp/elsewhere"
cp "$repo/install.sh" "$tmp/elsewhere/install.sh"
PATH="$fake_path" bash "$tmp/elsewhere/install.sh" --prefix "$tmp/gi" --yes > /dev/null
need "go install github.com/stanlrt/spindle/cmd/spindle@latest" "go install line"
need "gobin $tmp/gi" "GOBIN line"
need "spindle install --yes" "non-checkout install line"
grep -q -- '--plugin-dir' "$FAKE_LOG" && { echo "FAIL: non-checkout passed --plugin-dir"; cat "$FAKE_LOG"; exit 1; }

# 6. Missing go.
reset_log
if PATH="/usr/bin:/bin" HOME="$tmp/home" bash -c 'command -v go' >/dev/null 2>&1; then
  echo "skip: real go on PATH, missing-go case not testable"
else
  if PATH="/usr/bin:/bin" bash "$repo/install.sh" --prefix "$tmp/bin" 2> "$tmp/err"; then echo "FAIL: ran without go"; exit 1; fi
  grep -qF "go is required" "$tmp/err" || { echo "FAIL: missing-go message"; exit 1; }
fi
echo PASS
