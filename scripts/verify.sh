#!/usr/bin/env bash
# verify.sh - the one gate. It checks and never rewrites; it fails on the first problem of each
# kind and says which. Run it before presenting work and before any commit.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)"
fail=0
step() { printf '== %s\n' "$1"; }

step "git hooks point at .githooks (scripts/install-hooks.sh)"
# In the workflow there is no developer clone to protect, so only a real clone must have them.
if [ "${CI:-}" = true ] || [ "$(git config core.hooksPath)" = .githooks ]; then echo "  ok"; else echo "  FAIL  run scripts/install-hooks.sh"; fail=1; fi

step "no personal or machine details in any file"
if bash scripts/check-personal.sh tree; then echo "  ok"; else fail=1; fi

step "the check's own tests"
if bash scripts/tests/check-personal.sh >/tmp/qm-check-tests.$$ 2>&1; then tail -1 /tmp/qm-check-tests.$$; else cat /tmp/qm-check-tests.$$; fail=1; fi
rm -f /tmp/qm-check-tests.$$

step "shell scripts parse"
for f in scripts/*.sh scripts/tests/*.sh .githooks/* .engineroom/up .engineroom/down; do bash -n "$f" || fail=1; done
[ "$fail" -eq 0 ] && echo "  ok"

if [ -f go.mod ]; then
  step "go: format, vet, tests"
  unformatted="$(gofmt -l . 2>/dev/null)"
  if [ -n "$unformatted" ]; then echo "  FAIL  gofmt: $unformatted"; fail=1; fi
  go vet ./... || fail=1
  go test ./... || fail=1
fi

[ "$fail" -eq 0 ] && echo "verify: passed" || echo "verify: FAILED"
exit "$fail"
