#!/usr/bin/env bash
# Installs spindle (prebuilt release binary by default, or built from source)
# and runs `spindle install`, which wires it into the harness.
# Usage: install.sh [--prefix DIR] [--dry-run] [--yes] [--prebuilt | --from-source]
# --dry-run stages into a temp dir, shows the harness changes, and leaves the
# prefix untouched.
set -euo pipefail

script_path="${BASH_SOURCE[0]:-}"
here=""
is_checkout=0
if [ -n "$script_path" ] && [ -f "$script_path" ]; then
  here="$(CDPATH= cd -- "$(dirname -- "$script_path")" && pwd)"
  if [ "$(head -1 "$here/go.mod" 2>/dev/null || true)" = "module github.com/stanlrt/spindle" ]; then
    is_checkout=1
  fi
fi

prefix="${SPINDLE_PREFIX:-$HOME/.local/bin}"
dry_run=""
yes=""
from_source=0
prebuilt=0

while [ $# -gt 0 ]; do
  case "$1" in
    --prefix) prefix="${2:?--prefix needs a directory}"; shift 2 ;;
    --dry-run) dry_run="--dry-run"; shift ;;
    --yes) yes="--yes"; shift ;;
    --from-source) from_source=1; shift ;;
    --prebuilt) prebuilt=1; shift ;;
    *) echo "install.sh: unknown argument: $1" >&2; exit 2 ;;
  esac
done

if [ "$from_source" -eq 1 ] && [ "$prebuilt" -eq 1 ]; then
  echo "install.sh: cannot combine --from-source and --prebuilt" >&2
  exit 2
fi

mode="prebuilt"
if [ "$from_source" -eq 1 ]; then
  mode="source"
elif [ "$prebuilt" -eq 1 ]; then
  mode="prebuilt"
elif [ "$is_checkout" -eq 1 ] && command -v go >/dev/null 2>&1; then
  mode="source"
fi

# Optional build lock for shared machines: set SPINDLE_GO_LOCK to a lock file.
# Unset or empty means no lock and no change to the caller's Go environment.
go_cmd() {
  if [ -n "${SPINDLE_GO_LOCK:-}" ] && command -v flock >/dev/null 2>&1; then
    flock "$SPINDLE_GO_LOCK" go "$@"
  else
    go "$@"
  fi
}

detect_os() {
  local raw="${SPINDLE_OS:-$(uname -s)}"
  case "$raw" in
    Linux|linux) echo "linux" ;;
    Darwin|darwin) echo "darwin" ;;
    *)
      echo "install.sh: unsupported OS: $raw (supported: linux, darwin)" >&2
      return 1
      ;;
  esac
}

detect_arch() {
  local raw="${SPINDLE_ARCH:-$(uname -m)}"
  case "$raw" in
    x86_64|amd64) echo "amd64" ;;
    arm64|aarch64) echo "arm64" ;;
    *)
      echo "install.sh: unsupported architecture: $raw (supported: amd64, arm64)" >&2
      return 1
      ;;
  esac
}

download_file() {
  local url="$1" dest="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL -o "$dest" "$url"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO- "$url" > "$dest"
  else
    echo "install.sh: curl or wget is required to download prebuilt binaries" >&2
    return 1
  fi
}

sha256_file() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  else
    echo "install.sh: sha256sum or shasum is required to verify downloads" >&2
    return 1
  fi
}

work_dir="$(mktemp -d)"
trap 'rm -rf "$work_dir"' EXIT

plugin_args=()
if [ "$mode" = "source" ]; then
  if ! command -v go >/dev/null 2>&1; then
    echo "install.sh: go is required (see go.mod for the version)" >&2
    exit 1
  fi

  if [ -n "$dry_run" ]; then
    bin_dir="$work_dir"
  else
    mkdir -p "$prefix"
    prefix="$(cd "$prefix" && pwd)"
    bin_dir="$prefix"
  fi

  if [ "$is_checkout" -eq 1 ]; then
    (cd "$here" && go_cmd build -o "$bin_dir/spindle" ./cmd/spindle)
    plugin_args=(--plugin-dir "$here")
  else
    GOBIN="$bin_dir" go_cmd install "github.com/stanlrt/spindle/cmd/spindle@${SPINDLE_VERSION:-latest}"
  fi
else
  os="$(detect_os)"
  arch="$(detect_arch)"
  asset="spindle-${os}-${arch}"

  if [ -n "${SPINDLE_RELEASE_BASE_URL:-}" ]; then
    base_url="${SPINDLE_RELEASE_BASE_URL%/}"
  elif [ -z "${SPINDLE_VERSION:-}" ] || [ "${SPINDLE_VERSION}" = "latest" ]; then
    base_url="https://github.com/stanlrt/spindle/releases/latest/download"
  else
    base_url="https://github.com/stanlrt/spindle/releases/download/${SPINDLE_VERSION}"
  fi

  sums_file="$work_dir/SHA256SUMS"
  tmp_bin="$work_dir/$asset"

  download_file "${base_url}/SHA256SUMS" "$sums_file"
  download_file "${base_url}/${asset}" "$tmp_bin"

  expected_sha="$(awk -v name="$asset" '
    {
      sub(/\r$/, "")
      f = $2
      sub(/^\*/, "", f)
      if (f == name) { print $1; exit }
    }
  ' "$sums_file")"
  if [ -z "$expected_sha" ] || [[ ! "$expected_sha" =~ ^[0-9a-fA-F]{64}$ ]]; then
    echo "install.sh: checksum for $asset not found in SHA256SUMS" >&2
    exit 1
  fi

  actual_sha="$(sha256_file "$tmp_bin")"
  expected_sha="$(printf '%s' "$expected_sha" | tr 'A-F' 'a-f')"
  actual_sha="$(printf '%s' "$actual_sha" | tr 'A-F' 'a-f')"
  if [ -z "$actual_sha" ] || [ "$actual_sha" != "$expected_sha" ]; then
    echo "install.sh: SHA-256 mismatch for $asset (expected $expected_sha, got ${actual_sha:-<empty>})" >&2
    exit 1
  fi

  if [ -n "$dry_run" ]; then
    bin_dir="$work_dir"
    cp "$tmp_bin" "$bin_dir/spindle"
    chmod 0755 "$bin_dir/spindle"
  else
    mkdir -p "$prefix"
    prefix="$(cd "$prefix" && pwd)"
    bin_dir="$prefix"
    tmp_dest="$bin_dir/.spindle.tmp.$$"
    cp "$tmp_bin" "$tmp_dest"
    chmod 0755 "$tmp_dest"
    mv -f "$tmp_dest" "$bin_dir/spindle"
  fi
fi

# Expand empty optional flags safely under set -u.
opts=()
[ -n "$dry_run" ] && opts+=("$dry_run")
[ -n "$yes" ] && opts+=("$yes")

"$bin_dir/spindle" install ${opts[@]+"${opts[@]}"} ${plugin_args[@]+"${plugin_args[@]}"}

if [ -n "$dry_run" ]; then
  echo "note: paths above use a temp build; the real install uses $prefix/spindle"
else
  case ":$PATH:" in
    *":$prefix:"*) ;;
    *) echo "note: add $prefix to PATH" ;;
  esac
fi
