#!/usr/bin/env bash
# Tests for scripts/check-personal.sh. Each check names what it would catch.
#
# The refused samples are assembled from pieces at run time, so this file holds none of the shapes
# it tests for and passes the scan itself. Proved able to fail: with the home path rule removed the
# first check goes red, and with the per-match comparison replaced by a per-line one the "beside an
# allowed example" check goes red.
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
check="$here/../check-personal.sh"
pass=0; fail=0
refused() { # label, text
  if printf '%s\n' "$2" | bash "$check" text sample >/dev/null 2>&1; then echo "  FAIL  refuses $1"; fail=$((fail + 1)); else echo "  ok    refuses $1"; pass=$((pass + 1)); fi
}
allowed() {
  if out="$(printf '%s\n' "$2" | bash "$check" text sample 2>&1)"; then echo "  ok    allows $1"; pass=$((pass + 1)); else echo "  FAIL  allows $1"; echo "        $out"; fail=$((fail + 1)); fi
}
U="/Us""ers"; H="/ho""me"; AT="@"; TS=".ts"".net"

refused "a home path on macOS"            "cd $U/jsmith/work"
refused "a home path on Linux"            "cd $H/jsmith/work"
refused "a private network host name"     "host box-1.tail0000$TS"
refused "a network address"               "connect to 10.1"".2.3 now"
refused "an email address"                "mail someone${AT}corp.io"
refused "a private key"                   "-----BEGIN OPENSSH PRIV""ATE KEY-----"
refused "a hosted-git access token"       "token gh""p_abcdefghijklmnopqrstuvwxyz0123"
refused "a model provider key"            "key sk""-ant-abcdefghijklmnop"
refused "a real value beside an allowed example" "see $U/you and $U/jsmith"

allowed "a placeholder home path"         "cd $U/you/work and $H/user/work"
allowed "the example network host"        "host example$TS"
allowed "loopback and documentation addresses" "listen on 127.0.0.1, call 192.0.2.10"
allowed "an example-domain email"         "mail dev${AT}example.com"
allowed "a version number that is not an address" "version 1.2.3 of the tool"
allowed "plain prose"                     "A client names a role and waits for a slot."
allowed "nothing at all"                  ""

# The modes that read git: a throwaway repository, so nothing here is touched.
T="$(mktemp -d)"; trap 'rm -rf "$T"' EXIT
( cd "$T" && git init -q . && git config user.email t${AT}example.com && git config user.name t )
printf 'cd %s/jsmith\n' "$U" > "$T/bad.txt"; printf 'fine\n' > "$T/good.txt"
if ( cd "$T" && bash "$check" tree >/dev/null 2>&1 ); then echo "  FAIL  tree refuses a file not yet added"; fail=$((fail + 1)); else echo "  ok    tree refuses a file not yet added"; pass=$((pass + 1)); fi
( cd "$T" && git add good.txt )
if ( cd "$T" && bash "$check" staged >/dev/null 2>&1 ); then echo "  ok    staged allows a clean change"; pass=$((pass + 1)); else echo "  FAIL  staged allows a clean change"; fail=$((fail + 1)); fi
( cd "$T" && git add bad.txt )
if ( cd "$T" && bash "$check" staged >/dev/null 2>&1 ); then echo "  FAIL  staged refuses an added line"; fail=$((fail + 1)); else echo "  ok    staged refuses an added line"; pass=$((pass + 1)); fi
# A removed line is the repair, not a leak: committing the bad file and then deleting its line passes.
( cd "$T" && git -c core.hooksPath=/dev/null commit -qm x && printf 'fixed\n' > bad.txt && git add bad.txt )
if ( cd "$T" && bash "$check" staged >/dev/null 2>&1 ); then echo "  ok    staged allows the change that removes a refused line"; pass=$((pass + 1)); else echo "  FAIL  staged allows the change that removes a refused line"; fail=$((fail + 1)); fi
bash "$check" nonsense >/dev/null 2>&1; [ $? -eq 2 ] && { echo "  ok    an unknown mode exits 2"; pass=$((pass + 1)); } || { echo "  FAIL  an unknown mode exits 2"; fail=$((fail + 1)); }

printf '\n%s passed, %s failed\n' "$pass" "$fail"
[ "$fail" -eq 0 ]
