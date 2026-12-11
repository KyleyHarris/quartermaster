#!/usr/bin/env bash
# Tests for scripts/release-notes.sh. Each check names what it would catch. Proved able to fail:
# with the heading match loosened to a prefix, the "v0.1.1 is not v0.1.10" check goes red, and with
# the empty-notes exit removed, "a heading with no notes" goes red.
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
notes="$here/../release-notes.sh"
pass=0; fail=0
T="$(mktemp -d)"; trap 'rm -rf "$T"' EXIT
ok() { echo "  ok    $1"; pass=$((pass + 1)); }
bad() { echo "  FAIL  $1"; [ -n "${2:-}" ] && printf '        %s\n' "$2"; fail=$((fail + 1)); }
cat > "$T/c.md" <<'MD'
# Changelog

## Unreleased

- Something not released yet.

## v0.1.10 (2026-12-20)

- The tenth patch.

## v0.1.1 (2026-12-11)

- First line.

- Second line.

## v0.1.0

- The first release.
MD
printf '# Changelog\n\n## v0.2.0\n\n## v0.1.0\n\n- x\n' > "$T/empty.md"

out="$(bash "$notes" v0.1.1 "$T/c.md")"
[ "$out" = "$(printf -- '- First line.\n\n- Second line.')" ] && ok "a dated heading gives the lines under it, blank lines inside kept and at the ends dropped" || bad "a dated heading gives its lines" "$out"
out="$(bash "$notes" v0.1.0 "$T/c.md")"
[ "$out" = "- The first release." ] && ok "an undated last section gives its lines" || bad "an undated last section gives its lines" "$out"
out="$(bash "$notes" v0.1.1 "$T/c.md")"
case "$out" in *tenth*|*not\ released*) bad "v0.1.1 is not v0.1.10, nor Unreleased (catches a prefix match taking another version's notes)" "$out" ;; *) ok "v0.1.1 is not v0.1.10, nor Unreleased (catches a prefix match taking another version's notes)" ;; esac
bash "$notes" v0.3.0 "$T/c.md" >/dev/null 2>&1; [ $? -eq 1 ] && ok "a version with no heading exits 1 (catches a release published with no notes)" || bad "a version with no heading exits 1"
bash "$notes" v0.2.0 "$T/empty.md" >/dev/null 2>&1; [ $? -eq 1 ] && ok "a heading with no notes exits 1 (catches a release published empty)" || bad "a heading with no notes exits 1"
bash "$notes" v0.1.0 "$T/missing.md" >/dev/null 2>&1; [ $? -eq 1 ] && ok "a missing file exits 1" || bad "a missing file exits 1"
bash "$notes" >/dev/null 2>&1; [ $? -eq 2 ] && ok "no version is a usage error, exit 2" || bad "no version is a usage error, exit 2"

printf '\n%s passed, %s failed\n' "$pass" "$fail"
[ "$fail" -eq 0 ]
