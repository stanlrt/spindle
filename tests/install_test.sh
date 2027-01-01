#!/usr/bin/env bash
# Runs install.sh in both prebuilt (zero-Go) and source modes. Touches no real config.
set -euo pipefail
repo="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

mkdir -p "$tmp/fakebin" "$tmp/nogo-bin" "$tmp/home" "$tmp/release" "$tmp/bad-release" "$tmp/missing-sum-release"

# Build a clean PATH with NO `go` binary, even if `/usr/bin/go` exists on the host.
for tool in bash sh uname mktemp rm mkdir cp mv chmod awk tr head dirname grep cat curl wget sha256sum shasum; do
  if p="$(command -v "$tool" 2>/dev/null)"; then
    ln -sf "$p" "$tmp/nogo-bin/$tool"
  fi
done
if PATH="$tmp/nogo-bin" command -v go >/dev/null 2>&1; then
  echo "FAIL: nogo-bin unexpectedly contains go"
  exit 1
fi

# Fake `go` for --from-source tests.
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

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# Create fake prebuilt release binaries for all supported OS/arch targets + SHA256SUMS.
make_fake_binary() {
  local path="$1" tag="$2"
  printf '#!/usr/bin/env bash\necho "prebuilt-%s $*" >> "$FAKE_LOG"\n' "$tag" > "$path"
}

: > "$tmp/release/SHA256SUMS"
for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
  asset="spindle-$target"
  make_fake_binary "$tmp/release/$asset" "$target"
  printf '%s  %s\n' "$(sha256_of "$tmp/release/$asset")" "$asset" >> "$tmp/release/SHA256SUMS"
done

# Tampered release: mismatched SHA-256 checksum.
cp "$tmp/release/spindle-linux-amd64" "$tmp/bad-release/spindle-linux-amd64"
printf '%s  %s\n' "0000000000000000000000000000000000000000000000000000000000000000" "spindle-linux-amd64" > "$tmp/bad-release/SHA256SUMS"

# Release with SHA256SUMS missing the requested asset.
cp "$tmp/release/spindle-linux-amd64" "$tmp/missing-sum-release/spindle-linux-amd64"
printf '%s  %s\n' "$(sha256_of "$tmp/release/spindle-darwin-arm64")" "spindle-darwin-arm64" > "$tmp/missing-sum-release/SHA256SUMS"

export FAKE_LOG="$tmp/log" HOME="$tmp/home" SPINDLE_GO_LOCK=""
unset GOFLAGS GOMAXPROCS SPINDLE_PREFIX SPINDLE_VERSION SPINDLE_RELEASE_BASE_URL SPINDLE_OS SPINDLE_ARCH
nogo_path="$tmp/nogo-bin"
fake_go_path="$tmp/fakebin:$tmp/nogo-bin"

reset_log() { : > "$FAKE_LOG"; }
need() { # need LINE MSG: fail unless LINE is an exact line of the log
  grep -qxF -- "$1" "$FAKE_LOG" || { echo "FAIL: $2"; cat "$FAKE_LOG"; exit 1; }
}

# Guard: install.sh must never set Go machine flags.
grep -q 'GOFLAGS\|GOMAXPROCS' "$repo/install.sh" && { echo "FAIL: install.sh sets Go machine flags"; exit 1; }

# Guard: public repo privacy (no personal paths, emails, or hardcoded model names in installer files).
for f in "$repo/install.sh" "$repo/README.md" "$repo/tests/install_test.sh"; do
  if grep -Eq '([/]home/[A-Za-z0-9._-]+|[/]Users/[A-Za-z0-9._-]+|[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}|(claude-(sonnet|opus|haiku|[0-9])|gpt-[0-9]|gemini-[0-9])[0-9a-zA-Z._-]*)' "$f"; then
    echo "FAIL: privacy guard triggered on $f"
    exit 1
  fi
done

# 1. Zero-Go prebuilt download (no `go` on PATH, local file:// release URL).
reset_log
SPINDLE_RELEASE_BASE_URL="file://$tmp/release" SPINDLE_OS="linux" SPINDLE_ARCH="amd64" \
  PATH="$nogo_path" bash "$repo/install.sh" --prefix "$tmp/prebuilt-bin" --yes > "$tmp/out1"
[ -x "$tmp/prebuilt-bin/spindle" ] || { echo "FAIL: prebuilt binary not installed executable"; exit 1; }
need "prebuilt-linux-amd64 install --yes" "prebuilt install line"
grep -qF "note: add $tmp/prebuilt-bin to PATH" "$tmp/out1" || { echo "FAIL: prebuilt PATH note"; exit 1; }
grep -q -- '--plugin-dir' "$FAKE_LOG" && { echo "FAIL: prebuilt passed --plugin-dir"; cat "$FAKE_LOG"; exit 1; }

# 1b. Cross-platform OS/arch detection (macOS arm64 via SPINDLE_OS/SPINDLE_ARCH + --prebuilt with go on PATH).
reset_log
SPINDLE_RELEASE_BASE_URL="file://$tmp/release" SPINDLE_OS="Darwin" SPINDLE_ARCH="aarch64" \
  PATH="$fake_go_path" bash "$repo/install.sh" --prebuilt --prefix "$tmp/darwin-bin" --yes > /dev/null
[ -x "$tmp/darwin-bin/spindle" ] || { echo "FAIL: darwin-arm64 binary not installed"; exit 1; }
need "prebuilt-darwin-arm64 install --yes" "darwin-arm64 install line"
grep -q '^go ' "$FAKE_LOG" && { echo "FAIL: --prebuilt invoked go"; cat "$FAKE_LOG"; exit 1; }

# 2. Piped execution (`curl | bash` equivalent: bash -s -- ... < install.sh) with NO `go` on PATH.
reset_log
(
  cd "$tmp/home"
  SPINDLE_RELEASE_BASE_URL="file://$tmp/release" SPINDLE_OS="linux" SPINDLE_ARCH="arm64" \
    PATH="$nogo_path" bash -s -- --prefix "$tmp/piped-bin" --yes < "$repo/install.sh" > "$tmp/out2"
)
[ -x "$tmp/piped-bin/spindle" ] || { echo "FAIL: piped install did not install binary"; exit 1; }
need "prebuilt-linux-arm64 install --yes" "piped install line"
grep -qF "note: add $tmp/piped-bin to PATH" "$tmp/out2" || { echo "FAIL: piped PATH note"; exit 1; }

# 3. Tampered checksum / SHA-256 mismatch fails closed (non-zero exit, $prefix/spindle not created).
reset_log
if SPINDLE_RELEASE_BASE_URL="file://$tmp/bad-release" SPINDLE_OS="linux" SPINDLE_ARCH="amd64" \
  PATH="$nogo_path" bash "$repo/install.sh" --prefix "$tmp/tampered-bin" --yes 2> "$tmp/err3"; then
  echo "FAIL: tampered SHA-256 succeeded"
  exit 1
fi
[ ! -e "$tmp/tampered-bin/spindle" ] || { echo "FAIL: tampered install created spindle binary"; exit 1; }
[ ! -e "$tmp/tampered-bin" ] || { echo "FAIL: tampered install touched prefix"; exit 1; }
grep -qF "SHA-256 mismatch" "$tmp/err3" || { echo "FAIL: missing mismatch message"; cat "$tmp/err3"; exit 1; }

# 3b. Missing checksum entry in SHA256SUMS also fails closed.
reset_log
if SPINDLE_RELEASE_BASE_URL="file://$tmp/missing-sum-release" SPINDLE_OS="linux" SPINDLE_ARCH="amd64" \
  PATH="$nogo_path" bash "$repo/install.sh" --prefix "$tmp/missing-sum-bin" --yes 2> "$tmp/err3b"; then
  echo "FAIL: missing checksum entry succeeded"
  exit 1
fi
[ ! -e "$tmp/missing-sum-bin/spindle" ] || { echo "FAIL: missing-sum install created spindle binary"; exit 1; }
grep -qF "checksum for spindle-linux-amd64 not found" "$tmp/err3b" || { echo "FAIL: missing-sum message"; cat "$tmp/err3b"; exit 1; }

# 4. --dry-run in prebuilt mode: prefix untouched, binary staged in temp dir, --dry-run passed on.
reset_log
SPINDLE_RELEASE_BASE_URL="file://$tmp/release" SPINDLE_OS="linux" SPINDLE_ARCH="amd64" \
  PATH="$nogo_path" bash "$repo/install.sh" --prefix "$tmp/dry-prebuilt" --dry-run > "$tmp/out4"
[ ! -e "$tmp/dry-prebuilt" ] || { echo "FAIL: prebuilt dry run touched the prefix"; exit 1; }
need "prebuilt-linux-amd64 install --dry-run" "prebuilt dry-run install line"
grep -q 'note: add' "$tmp/out4" && { echo "FAIL: prebuilt dry run printed PATH note"; exit 1; }
grep -qxF -- "note: paths above use a temp build; the real install uses $tmp/dry-prebuilt/spindle" "$tmp/out4" || { echo "FAIL: prebuilt dry-run temp path note"; cat "$tmp/out4"; exit 1; }

# 5. Local checkout --from-source build with fake `go` (and relative prefix, SPINDLE_PREFIX, dry-run).
reset_log
PATH="$fake_go_path" bash "$repo/install.sh" --from-source --prefix "$tmp/src-bin" --yes > "$tmp/out5"
need "go build -o $tmp/src-bin/spindle ./cmd/spindle" "from-source build line"
need "spindle install --yes --plugin-dir $repo" "from-source install line"
grep -qF "note: add $tmp/src-bin to PATH" "$tmp/out5" || { echo "FAIL: from-source PATH note"; exit 1; }

# 5b. Relative prefix is resolved against the caller's cwd, before any build.
reset_log
mkdir -p "$tmp/cwd"
(cd "$tmp/cwd" && PATH="$fake_go_path" bash "$repo/install.sh" --from-source --prefix rel/bin --yes > "$tmp/out5b")
[ -x "$tmp/cwd/rel/bin/spindle" ] || { echo "FAIL: relative prefix not created under cwd"; exit 1; }
need "go build -o $tmp/cwd/rel/bin/spindle ./cmd/spindle" "relative build line"
need "spindle install --yes --plugin-dir $repo" "relative install line"

# 5c. SPINDLE_PREFIX is used when --prefix is absent (default local checkout with go builds from source).
reset_log
SPINDLE_PREFIX="$tmp/envbin" PATH="$fake_go_path" bash "$repo/install.sh" --yes > /dev/null
need "go build -o $tmp/envbin/spindle ./cmd/spindle" "SPINDLE_PREFIX build line"

# 5d. Source dry run: prefix untouched, binary built in temp dir, --dry-run passed on.
reset_log
PATH="$fake_go_path" bash "$repo/install.sh" --from-source --prefix "$tmp/dry-src" --dry-run > "$tmp/out5d"
[ ! -e "$tmp/dry-src" ] || { echo "FAIL: source dry run touched the prefix"; exit 1; }
grep -q '^go build -o .*/spindle ./cmd/spindle$' "$FAKE_LOG" || { echo "FAIL: source dry-run build line"; cat "$FAKE_LOG"; exit 1; }
grep -q "go build -o $tmp/dry-src/" "$FAKE_LOG" && { echo "FAIL: source dry run built into prefix"; exit 1; }
grep -q '^spindle install --dry-run --plugin-dir ' "$FAKE_LOG" || { echo "FAIL: source dry-run install line"; cat "$FAKE_LOG"; exit 1; }
grep -q 'note: add' "$tmp/out5d" && { echo "FAIL: source dry run printed PATH note"; exit 1; }
grep -qxF -- "note: paths above use a temp build; the real install uses $tmp/dry-src/spindle" "$tmp/out5d" || { echo "FAIL: source dry-run temp path note"; cat "$tmp/out5d"; exit 1; }

# 5e. Outside a checkout with --from-source: go install into the prefix, no --plugin-dir.
reset_log
mkdir -p "$tmp/elsewhere"
cp "$repo/install.sh" "$tmp/elsewhere/install.sh"
PATH="$fake_go_path" bash "$tmp/elsewhere/install.sh" --from-source --prefix "$tmp/gi" --yes > /dev/null
need "go install github.com/stanlrt/spindle/cmd/spindle@latest" "go install line"
need "gobin $tmp/gi" "GOBIN line"
need "spindle install --yes" "non-checkout install line"
grep -q -- '--plugin-dir' "$FAKE_LOG" && { echo "FAIL: non-checkout passed --plugin-dir"; cat "$FAKE_LOG"; exit 1; }

# 6. Missing `go` fails cleanly when --from-source is requested.
reset_log
if PATH="$nogo_path" bash "$repo/install.sh" --from-source --prefix "$tmp/no-go-src" 2> "$tmp/err6"; then
  echo "FAIL: --from-source ran without go"
  exit 1
fi
[ ! -e "$tmp/no-go-src" ] || { echo "FAIL: missing-go --from-source touched prefix"; exit 1; }
grep -qF "go is required" "$tmp/err6" || { echo "FAIL: missing-go message"; cat "$tmp/err6"; exit 1; }

echo PASS
