#!/usr/bin/env bash
# check-personal.sh - refuse text that carries a real person's or machine's details.
#
# Why: this repository is public and its history cannot be taken back. A home path, a private
# network host name, an address or a credential that reaches a commit stays reachable for good.
# So the shapes such details take are refused before they land, by the git hooks in .githooks/,
# by scripts/verify.sh and by the workflow that runs on every push.
#
# What it cannot catch, stated plainly: a private name that has no recognisable shape (a project,
# a customer, a person). Those are a matter for the author; examples use invented names.
#
# Usage:
#   check-personal.sh text [label]   scan stdin
#   check-personal.sh staged         scan the lines a commit would add
#   check-personal.sh tree           scan every file git tracks or would track
# Prints "<label>: <kind>: <line>" for each offending line and exits 1 if there was one.
set -uo pipefail

found=0

# rule <label> <text> <kind> <refused> <allowed>: the two patterns are extended regular
# expressions. Every match of <refused> on a line is compared with <allowed> on its own, so an
# invented example on a line does not excuse a real value beside it.
rule() {
  local label="$1" text="$2" kind="$3" refused="$4" allowed="$5" line hit
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    while IFS= read -r hit; do
      [ -n "$hit" ] || continue
      if ! printf '%s' "$hit" | grep -qxE -- "$allowed"; then
        printf '%s: %s: %s\n' "$label" "$kind" "$line" | cut -c1-200
        found=1
        break
      fi
    done < <(printf '%s\n' "$line" | grep -oE -- "$refused")
  done < <(printf '%s\n' "$text" | grep -E -- "$refused")
}

# scan <label>: stdin is the text. The allowed forms are the invented and reserved ones examples
# are written with: placeholder user names, the example domains, the loopback and unspecified
# addresses, and the three address ranges reserved for documentation.
scan() {
  local label="$1" text
  text="$(cat)"
  [ -n "$text" ] || return 0
  rule "$label" "$text" "home path" \
    '/(Users|home)/[A-Za-z0-9._-]+' \
    '/(Users|home)/(you|user|example|alice|bob|runner|Shared)'
  rule "$label" "$text" "private network host" \
    '[A-Za-z0-9-]+\.ts\.net' \
    'example\.ts\.net'
  rule "$label" "$text" "network address" \
    '[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}' \
    '127\.0\.0\.1|0\.0\.0\.0|192\.0\.2\.[0-9]+|198\.51\.100\.[0-9]+|203\.0\.113\.[0-9]+'
  rule "$label" "$text" "email address" \
    '[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}' \
    '[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+\.)*(example\.(com|org|net)|users\.noreply\.github\.com)'
  rule "$label" "$text" "private key" \
    '-----BEGIN [A-Z ]*PRIVATE KEY-----' \
    'never-allowed'
  rule "$label" "$text" "access token" \
    'sk-ant-[A-Za-z0-9_-]{10,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[abprs]-[A-Za-z0-9-]{10,}' \
    'never-allowed'
}

case "${1:-}" in
  text)
    scan "${2:-text}"
    ;;
  staged)
    scan "staged change" < <(git diff --cached -U0 --no-color | grep -E '^\+' | grep -vE '^\+\+\+ ' | sed 's/^+//')
    ;;
  tree)
    while IFS= read -r -d '' f; do
      [ -f "$f" ] || continue
      # A file with no readable text (an image, a binary) carries nothing to scan.
      grep -Iq . "$f" 2>/dev/null || continue
      scan "$f" < "$f"
    done < <(git ls-files -z --cached --others --exclude-standard)
    ;;
  *)
    echo "usage: check-personal.sh text [label] | staged | tree" >&2
    exit 2
    ;;
esac
exit "$found"
