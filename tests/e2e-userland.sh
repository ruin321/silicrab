#!/bin/bash
# Smoke-test the userland (sx): applets, shell syntax, pipelines, redirections.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
sx=${SX:-$here/../bin/sx-linux-amd64}
[ -x "$sx" ] || { echo "missing $sx (run userland/build.sh)" >&2; exit 1; }

fail=0
check() { # name expected command...
    local name=$1 want=$2; shift 2
    local got
    got=$("$@" 2>&1)
    if [ "$got" = "$want" ]; then
        echo "ok   $name"
    else
        echo "FAIL $name"
        echo "  want: $want"
        echo "  got : $got"
        fail=1
    fi
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

if [ "$("$sx" --applets | wc -w)" = 55 ]; then echo "ok   applet count"; else echo "FAIL applet count"; fail=1; fi
check "echo+arith-free" "a b" "$sx" echo a b
check "pipe" "3" "$sx" sh -c 'printf "a\nb\nc\n" | wc -l'
check "redir" "hi" "$sx" sh -c 'echo hi > '"$tmp"'/f; cat '"$tmp"'/f'
check "append" "hi
ho" "$sx" sh -c 'echo hi > '"$tmp"'/g; echo ho >> '"$tmp"'/g; cat '"$tmp"'/g'
check "and-or" "fallback" "$sx" sh -c 'false || echo fallback'
check "and-and" "ok" "$sx" sh -c 'true && echo ok'
check "var" "v=1" "$sx" sh -c 'a=1; echo "v=\$a"'
check "cmdsubst" "$(uname -m)" "$sx" sh -c 'uname -m'
check "glob" "1" "$sx" sh -c 'touch '"$tmp"'/x1; ls '"$tmp"'/x* | wc -l'
check "grep -c" "2" "$sx" sh -c 'printf "a\nb\na\n" | grep -c a'
check "sort -n" "1" "$sx" sh -c 'printf "3\n1\n2\n" | sort -n | head -1'
check "find" "$tmp/x1" "$sx" find "$tmp" -name x1
check "test -f" "yes" "$sx" sh -c '[ -f '"$tmp"'/x1 ] && echo yes'
check "ls -l symlink" "sh -> sx" "$sx" sh -c 'ln -s sx '"$tmp"'/sh; ls -l '"$tmp"'/sh | sed "s/.*sh -> /sh -> /"'
check "no busybox" "" "$sx" sh -c 'ls /bin/busybox 2>/dev/null'

echo
[ $fail -eq 0 ] && echo "userland: all checks passed" || { echo "userland: FAILURES"; exit 1; }
