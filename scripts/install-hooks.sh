#!/usr/bin/env bash
# install-hooks.sh - point git at .githooks/ so every commit and push in this clone is checked for
# personal or machine details. Run once per clone; scripts/verify.sh fails until it has been.
set -eu
cd "$(git rev-parse --show-toplevel)"
git config core.hooksPath .githooks
echo "git hooks: .githooks (pre-commit, commit-msg, pre-push)"
