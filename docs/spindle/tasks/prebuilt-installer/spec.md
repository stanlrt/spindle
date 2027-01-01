# Prebuilt Release Binary Installer (Zero Go Required)

Spindle already publishes cross-platform binaries (`spindle-linux-amd64`, `spindle-linux-arm64`, `spindle-darwin-amd64`, `spindle-darwin-arm64`, `spindle-windows-amd64.exe`) and `SHA256SUMS` on GitHub Releases. Users should not need Go installed to install Spindle.

## Scope

1. **`install.sh`:**
   - Must work both when executed directly (`./install.sh`) AND when piped over stdin (`curl -fsSL https://raw.githubusercontent.com/stanlrt/spindle/main/install.sh | bash` or `bash -s -- --yes`). Handle `${BASH_SOURCE[0]:-}` / `$0` safely when piped (never fail `dirname -- "$0"` or assume a local repo).
   - Detect OS (`uname -s`: `Linux` -> `linux`, `Darwin` -> `darwin`) and architecture (`uname -m`: `x86_64`/`amd64` -> `amd64`, `arm64`/`aarch64` -> `arm64`), supporting optional `SPINDLE_OS` / `SPINDLE_ARCH` env overrides for testing.
   - Download `spindle-<os>-<arch>` and `SHA256SUMS` using `curl -fsSL` (fallback `wget -qO-`) from `${SPINDLE_RELEASE_BASE_URL}` when set, otherwise:
     - `https://github.com/stanlrt/spindle/releases/latest/download` when `SPINDLE_VERSION` is unset or `latest`, or
     - `https://github.com/stanlrt/spindle/releases/download/${SPINDLE_VERSION}` when `SPINDLE_VERSION` is a tag like `v0.1.10`.
   - Verify SHA-256 of the downloaded binary against `SHA256SUMS` using `sha256sum` (Linux) or `shasum -a 256` (macOS). Fail closed (non-zero exit, never touch `$prefix/spindle`) if the checksum is missing or mismatches!
   - Support `--from-source` flag (and automatic source build ONLY when running inside a local checkout where `go.mod` starts with `module github.com/stanlrt/spindle` AND `--from-source` is passed OR `go` is available when invoked as `./install.sh` from a checkout — wait: keep behavior predictable:
     - When invoked via `curl | bash` (not inside a checkout) OR when `--prebuilt` is passed: always download the prebuilt binary with ZERO Go dependency!
     - When invoked from a local checkout (`./install.sh`) WITHOUT `--from-source`: build from source if `go` is present, OR download prebuilt binary if `go` is absent; with `--from-source`, require `go` and build from source!
     - Preserve existing `--prefix`, `--dry-run`, `--yes`, `SPINDLE_PREFIX`, and `SPINDLE_GO_LOCK` flags cleanly.
   - Run `"$bin_dir/spindle" install ...` at the end just like before.

2. **`tests/install_test.sh`:**
   - Update tests to cover:
     1. Zero-Go prebuilt download (with `PATH` containing NO `go` binary, using a local `file://` or fake `curl` via `SPINDLE_RELEASE_BASE_URL`), verifying SHA-256 check passes, binary is installed executable, and `spindle install` runs.
     2. Piped execution (`bash -s -- --prefix ... --yes < install.sh`) with no `go` on `PATH`.
     3. Tampered checksum / SHA-256 mismatch fails closed (non-zero exit, `$prefix/spindle` not created).
     4. `--dry-run` leaves `$prefix` untouched and passes `--dry-run` to `spindle install`.
     5. Local checkout `--from-source` build with fake `go` (and missing `go` fails cleanly with `--from-source`).
   - Keep `GOFLAGS`/`GOMAXPROCS` guard intact.

3. **`README.md`:**
   - Update Quick start: state `Requires Git 2.41+.` (remove `and Go`).
   - Make Step 1 the zero-Go one-liner:
     ```sh
     curl -fsSL https://raw.githubusercontent.com/stanlrt/spindle/main/install.sh | bash
     ```
   - Keep `go install github.com/stanlrt/spindle/cmd/spindle@latest && spindle install` as a one-line parenthetical alternative for building from source.

## Decisions

- **Fail-closed SHA-256 verification:** Never execute or install a downloaded binary without verifying its exact SHA-256 entry in `SHA256SUMS`.
- **Works piped (`curl | bash`) AND as `./install.sh`:** Never assume `$0` is a file path on disk.
- **No external dependencies beyond standard `curl`/`wget` + `sha256sum`/`shasum`.**
- **Public repo privacy:** Zero personal paths, emails, private repos, or hardcoded model names.
