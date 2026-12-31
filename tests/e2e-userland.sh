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

if [ "$("$sx" --applets | wc -w)" = 59 ]; then echo "ok   applet count"; else echo "FAIL applet count"; fail=1; fi
check "echo+arith-free" "a b" "$sx" echo a b
check "pipe" "3" "$sx" sh -c 'printf "a\nb\nc\n" | wc -l'
check "redir" "hi" "$sx" sh -c 'echo hi > '"$tmp"'/f; cat '"$tmp"'/f'
check "append" "hi
ho" "$sx" sh -c 'echo hi > '"$tmp"'/g; echo ho >> '"$tmp"'/g; cat '"$tmp"'/g'
check "and-or" "fallback" "$sx" sh -c 'false || echo fallback'
check "and-and" "ok" "$sx" sh -c 'true && echo ok'
check "var" "v=1" "$sx" sh -c 'a=1; echo v=$a'
check "cmdsubst" "$(uname -m)" "$sx" sh -c 'uname -m'
check "glob" "1" "$sx" sh -c 'touch '"$tmp"'/x1; ls '"$tmp"'/x* | wc -l'
check "grep -c" "2" "$sx" sh -c 'printf "a\nb\na\n" | grep -c a'
check "sort -n" "1" "$sx" sh -c 'printf "3\n1\n2\n" | sort -n | head -1'
check "find" "$tmp/x1" "$sx" find "$tmp" -name x1
check "test -f" "yes" "$sx" sh -c '[ -f '"$tmp"'/x1 ] && echo yes'
check "ls -l symlink" "sh -> sx" "$sx" sh -c 'ln -s sx '"$tmp"'/sh; ls -l '"$tmp"'/sh | sed "s/.*sh -> /sh -> /"'
check "if/elif/else" "b" "$sx" sh -c 'x=2; if [ "$x" = 1 ]; then echo a; elif [ "$x" = 2 ]; then echo b; else echo c; fi'
check "if false" "no" "$sx" sh -c 'if false; then echo yes; else echo no; fi'
check "nested if" "inner" "$sx" sh -c 'if true; then if false; then echo x; else echo inner; fi; fi'
check "for loop" "1 2 3 " "$sx" sh -c 'for i in 1 2 3; do printf "%s " "$i"; done; echo'
check "for glob" "3" "$sx" sh -c 'touch '"$tmp"'/gx1 '"$tmp"'/gx2 '"$tmp"'/gx3; for f in '"$tmp"'/gx*; do echo "$f"; done | wc -l'
check "while" "3" "$sx" sh -c 'n=1; while [ "$n" -lt 3 ]; do n=3; echo "$n"; done | tail -1'
check "until" "3" "$sx" sh -c 'n=0; until [ "$n" = 3 ]; do n=3; done; echo "$n"'
check "break/continue" "1 3 " "$sx" sh -c 'for i in 1 2 3 4; do if [ "$i" = 2 ]; then continue; fi; if [ "$i" = 4 ]; then break; fi; printf "%s " "$i"; done; echo'
check "case" "b" "$sx" sh -c 'v=beta; case "$v" in a*) echo a;; b*) echo b;; *) echo other;; esac'
check "case alt" "ab" "$sx" sh -c 'v=b; case "$v" in a|b) echo ab;; *) echo no;; esac'
check "function" "hi bob" "$sx" sh -c 'greet() { echo "hi $1"; }; greet bob'
check "function return" "7" "$sx" sh -c 'f() { return 7; }; f; echo $?'
check "function shift" "b c" "$sx" sh -c 'f() { shift; echo "$*"; }; f a b c'
check "positional" "2 a b" "$sx" sh -c 'set -- a b; echo "$# $1 $2"'
check "subshell" "sub" "$sx" sh -c '(echo sub)'
check "brace group" "grp" "$sx" sh -c '{ echo grp; }'
check "heredoc" "hi x" "$sx" sh -c 'v=x
cat <<E
hi $v
E'
check "heredoc quoted" 'hi $v' "$sx" sh -c "cat <<'E'
hi \$v
E"
check "2>&1" "1" "$sx" sh -c 'ls /nope 2>&1 | wc -l'
check "pipe builtin" "1" "$sx" sh -c 'set | grep -c "^PATH="'
check "eval" "5" "$sx" sh -c 'c="echo 5"; eval "$c"'
check "local-var-in-script" "v=9" "$sx" sh -c 'v=9; echo "v=$v"'
# mkfs.ext2: the installer formats with this, so it has to produce a filesystem
# that e2fsprogs itself accepts. e2fsck is the referee; skip when it is absent.
if command -v e2fsck >/dev/null 2>&1 && command -v dumpe2fs >/dev/null 2>&1; then
    img="$tmp/fs.img"
    truncate -s 64M "$img"
    "$sx" mkfs.ext2 -q -L e2test "$img" || fail=1
    errs=$(e2fsck -fn "$img" 2>&1 | grep -c 'Fix?\|conflict\|corrupt\|invalid\|WARNING' || true)
    if [ "$errs" = 0 ]; then echo "ok   mkfs.ext2 image passes e2fsck"; else echo "FAIL mkfs.ext2 image has $errs complaints"; fail=1; fi
    label=$(dumpe2fs -h "$img" 2>/dev/null | sed -n 's/^Filesystem volume name: *//p')
    if [ "$label" = "e2test" ]; then echo "ok   mkfs.ext2 label"; else echo "FAIL mkfs.ext2 label ($label)"; fail=1; fi
    # refuse to clobber an existing filesystem without -F
    if "$sx" mkfs.ext2 -q "$img" >/dev/null 2>&1; then echo "FAIL mkfs.ext2 overwrote an existing fs"; fail=1; else echo "ok   mkfs.ext2 refuses to overwrite"; fi
else
    echo "skip mkfs.ext2 checks (no e2fsprogs)"
fi

# the question is whether *our* toybox has a busybox applet, not whether the
# machine running the test happens to have one installed (CI images do)
check "no busybox applet" "" env SX="$sx" sh -c '"$SX" --applets | grep -w busybox' 

echo
[ $fail -eq 0 ] && echo "userland: all checks passed" || { echo "userland: FAILURES"; exit 1; }
