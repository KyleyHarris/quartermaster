#!/usr/bin/env bash
# release-notes.sh VERSION [FILE] - print the notes CHANGELOG.md (or FILE) holds for VERSION: the
# lines under its "## VERSION" heading, up to the next "## " heading, without the heading itself
# and without blank lines at either end. The release workflow publishes them (D-027).
#
# Exits 1 when the file has no heading for VERSION or the section has no notes, so a tag pushed
# before its notes were written stops the release instead of publishing it empty; 2 for a usage
# error.
set -uo pipefail
[ $# -ge 1 ] && [ $# -le 2 ] && [ -n "$1" ] || { echo "usage: release-notes.sh VERSION [FILE]" >&2; exit 2; }
version="$1"
file="${2:-$(git rev-parse --show-toplevel)/CHANGELOG.md}"
[ -f "$file" ] || { echo "release-notes: no $file" >&2; exit 1; }
# The heading is "## v0.1.1" or "## v0.1.1 (2026-12-11)": the version, then the end of the line or
# a space, so v0.1.1 never takes v0.1.10's notes.
notes="$(awk -v v="$version" '
  /^## / { if (inside) exit; h = substr($0, 4); if (h == v || index(h, v " ") == 1) { inside = 1; next } }
  inside { print }
' "$file" | sed -e '/./,$!d' | sed -e ':a' -e '/^\n*$/{$d;N;ba' -e '}')"
[ -n "$notes" ] || { echo "release-notes: $file has no notes for $version (a \"## $version\" heading with lines under it)" >&2; exit 1; }
printf '%s\n' "$notes"
