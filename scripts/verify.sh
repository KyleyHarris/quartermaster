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

step "the release notes script's tests"
if bash scripts/tests/release-notes.sh >/tmp/qm-notes-tests.$$ 2>&1; then tail -1 /tmp/qm-notes-tests.$$; else cat /tmp/qm-notes-tests.$$; fail=1; fi
rm -f /tmp/qm-notes-tests.$$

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

if [ -f ui/package.json ]; then
  # The live view's page (D-023): its own checks, then a fresh build compared with the one
  # committed in internal/webui/dist, which is what the binary embeds. A change to the page that
  # was not built, or a build edited by hand, fails here.
  step "the live view and the help site: format, types, lint, tests, and the committed build matches its source"
  if [ ! -d ui/node_modules ]; then
    echo "  FAIL  run: (cd ui && npm ci)"; fail=1
  else
    # A TypeScript 6 package elsewhere in the tree can put its own tsc first, so the compiler is
    # run by its path and its version is checked.
    if ! node ui/node_modules/typescript/bin/tsc --version | grep -q '^Version 7\.'; then
      echo "  FAIL  the compiler is not TypeScript 7"; fail=1
    fi
    (cd ui && npx --no-install prettier --check . >/dev/null) || { echo "  FAIL  prettier: run (cd ui && npm run format)"; fail=1; }
    (cd ui && npm run -s typecheck) || fail=1
    (cd ui && npm run -s lint) || fail=1
    (cd ui && npx --no-install vitest run --reporter=dot >/dev/null 2>&1) || { (cd ui && npx --no-install vitest run); fail=1; }
    built="$(mktemp -d)"
    if (cd ui && npx --no-install vite build --outDir "$built" --emptyOutDir --logLevel error); then
      if ! diff -r "$built" internal/webui/dist >/dev/null; then
        echo "  FAIL  internal/webui/dist is not the build of ui/: run (cd ui && npm run build)"
        diff -r "$built" internal/webui/dist | head -5
        fail=1
      fi
    else
      fail=1
    fi
    rm -rf "$built"
    # The help site (D-024) is plain HTML and CSS, checked for format with the page's prettier.
    (cd ui && npx --no-install prettier --check ../site >/dev/null) || { echo "  FAIL  prettier: run (cd ui && npx prettier --write ../site)"; fail=1; }
    [ "$fail" -eq 0 ] && echo "  ok"
  fi
fi

[ "$fail" -eq 0 ] && echo "verify: passed" || echo "verify: FAILED"
exit "$fail"
