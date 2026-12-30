#!/usr/bin/env bash
# Proves scripts/scoped-check.sh on a small temporary Go module: clean code,
# non-Go / deleted / build-excluded folders pass, and planted formatting, vet,
# and exhaustive switch faults fail.
set -euo pipefail
repo="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

mod="$tmp/mod"
mkdir -p "$mod/scripts" "$mod/good" "$mod/docs" "$mod/excluded" "$mod/badfmt" "$mod/badvet" "$mod/badswitch"
cp "$repo/scripts/scoped-check.sh" "$mod/scripts/scoped-check.sh"
chmod +x "$mod/scripts/scoped-check.sh"

cat > "$mod/go.mod" <<'EOF'
module example.com/scopedtest

go 1.22
EOF

cat > "$mod/good/good.go" <<'EOF'
package good

type kind int

const (
	kindA kind = iota
	kindB
)

func Name(k kind) string {
	switch k {
	case kindA:
		return "a"
	case kindB:
		return "b"
	}
	return ""
}
EOF

printf '# docs only\n' > "$mod/docs/README.md"

cat > "$mod/excluded/only_ignored.go" <<'EOF'
//go:build ignore

package excluded

func Unused() {}
EOF

cat > "$mod/badfmt/badfmt.go" <<'EOF'
package badfmt
func   Unformatted(  )int{return 1}
EOF

cat > "$mod/badvet/badvet.go" <<'EOF'
package badvet

import "fmt"

func Bad() {
	_ = fmt.Sprintf("%d", "not-a-number")
}
EOF

cat > "$mod/badswitch/badswitch.go" <<'EOF'
package badswitch

type color int

const (
	red color = iota
	blue
)

func Name(c color) string {
	switch c {
	case red:
		return "red"
	}
	return ""
}
EOF

fail() { echo "FAIL: $1" >&2; exit 1; }

# 1. Clean Go package passes.
bash "$mod/scripts/scoped-check.sh" ./good || fail "clean package failed"

# 2. Folder without Go files, deleted folder, and build-excluded folder pass.
bash "$mod/scripts/scoped-check.sh" ./docs ./gone ./excluded || fail "skipped folders failed"

# 3. Planted formatting fault fails with gofmt before running vet.
if out=$(bash "$mod/scripts/scoped-check.sh" ./badfmt 2>&1); then
  fail "unformatted file passed"
fi
grep -q 'gofmt:' <<< "$out" || fail "formatting failure did not mention gofmt: $out"

# 4. Planted vet fault fails.
if out=$(bash "$mod/scripts/scoped-check.sh" ./badvet 2>&1); then
  fail "planted vet fault passed"
fi
grep -q 'Sprintf' <<< "$out" || fail "vet failure did not report Sprintf fault: $out"

# 5. Planted missing switch case fails exhaustive.
if out=$(bash "$mod/scripts/scoped-check.sh" ./badswitch 2>&1); then
  fail "planted missing switch case passed"
fi
grep -q 'missing cases in .*switch:.*blue' <<< "$out" || fail "exhaustive failure did not report missing case: $out"

echo PASS
