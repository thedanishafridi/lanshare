#!/usr/bin/env bash
# Starts two real nodes on this computer, types into their menus, and checks what happened.
# Run it with: make test
set -u
cd "$(dirname "$0")/.."
BIN=$PWD/lanshare
T=$(mktemp -d)
UDP=$((20000 + RANDOM % 10000))
ALICE=$((30000 + RANDOM % 10000))
BOB=$((ALICE + 1))
declare -A KEYS PIDS
failed=0

cleanup() {
    for pid in "${PIDS[@]}"; do kill -9 "$pid" 2>/dev/null; done
    rm -rf "$T"
}
trap cleanup EXIT

pass() { echo "ok    $1"; }
fail() { echo "FAIL  $1"; failed=1; }
check() { if eval "$2"; then pass "$1"; else fail "$1"; fi; }

# wait_until SECONDS CONDITION
wait_until() {
    local end=$((SECONDS + $1))
    until eval "$2"; do
        ((SECONDS >= end)) && return 1
        sleep 0.1
    done
}
soon() { if wait_until 15 "$2"; then pass "$1"; else fail "$1"; fi; }

start() { # start NAME PORT
    mkfifo "$T/$1.in"
    "$BIN" --name "$1" --port "$2" --discovery-port "$UDP" --dir "$T/$1" <>"$T/$1.in" >"$T/$1.out" 2>&1 &
    PIDS[$1]=$!
    exec {fd}<>"$T/$1.in"
    KEYS[$1]=$fd
    wait_until 5 "grep -q '0  Quit' $T/$1.out"
}
type_in() { printf '%s\n' "$2" >&"${KEYS[$1]}"; }
children() { pgrep -P "${PIDS[$1]}" | wc -l; }
same() { [ "$(sha256sum <"$1")" = "$(sha256sum <"$2")" ]; } 2>/dev/null

start Alice "$ALICE"
start Bob "$BOB"
A=$T/Alice B=$T/Bob

# Devices find each other
soon "Alice finds Bob by broadcast" "type_in Alice 1; sleep 0.3; grep -q 'Bob  (' $T/Alice.out"
soon "Bob finds Alice by broadcast" "type_in Bob 1; sleep 0.3; grep -q 'Alice  (' $T/Bob.out"

# Browse and download
head -c 20000000 /dev/urandom >"$B/shared/a big file (1).bin"
: >"$B/shared/empty.txt"
echo secret >"$B/secret.txt"
echo hidden >"$B/shared/.hidden"
ln -s ../secret.txt "$B/shared/link.txt"
for line in 2 1 1; do type_in Alice "$line"; sleep 0.5; done
soon "download: 20 MB arrives with the same content" "same '$A/downloads/a big file (1).bin' '$B/shared/a big file (1).bin'"
type_in Alice ""
for line in 2 1 2; do type_in Alice "$line"; sleep 0.5; done
soon "download: an empty file works" "[ -f $A/downloads/empty.txt ]"
type_in Alice ""
check "list: links and hidden files aren't shown" "! grep -qE 'link.txt|hidden' $T/Alice.out"
soon "history: the sender records it too" "grep -q 'completed.*sent to.*Alice.*a big file' $B/history.log"

# Send, accept, decline
head -c 5000000 /dev/urandom >"$T/photo.jpg"
send() { for line in 3 1 "$1"; do type_in Alice "$line"; sleep 0.3; done; }
send "$T/photo.jpg"
soon "send: Bob is asked first" "grep -q 'Alice .* wants to send photo.jpg' $T/Bob.out"
check "send: nothing is written before the answer" "[ -z \"\$(ls $B/downloads)\" ]"
type_in Bob 5; type_in Bob y
soon "send: arrives after a yes" "same $T/photo.jpg $B/downloads/photo.jpg"
type_in Alice ""
send "$T/photo.jpg"
soon "send: Bob is asked again" "[ \$(grep -c 'wants to send photo.jpg' $T/Bob.out) = 2 ]"
type_in Bob 5; type_in Bob y
soon "send: a second file with the same name keeps both" "same $T/photo.jpg '$B/downloads/photo (2).jpg'"
type_in Alice ""
send "$T/photo.jpg"
soon "send: Bob is asked a third time" "[ \$(grep -c 'wants to send photo.jpg' $T/Bob.out) = 3 ]"
type_in Bob 5; type_in Bob n
soon "send: a no reaches Alice" "grep -q 'photo.jpg failed: Declined' $T/Alice.out"
type_in Alice ""
check "send: the declined file isn't there" "[ ! -e '$B/downloads/photo (3).jpg' ]"

# Requests no menu would send
ask() { # ask REQUEST: sends one line to Bob and prints the first line of the reply
    exec {s}<>"/dev/tcp/127.0.0.1/$BOB"
    printf '%s\n' "$1" >&"$s"
    timeout 5 head -n 1 <&"$s"
    exec {s}>&-
}
check "a path outside shared/ is refused" "ask 'GET x ..%2Fsecret.txt' | grep -q ^ERR"
check "a link out of shared/ is refused" "ask 'GET x link.txt' | grep -q ^ERR"
check "a hidden file is refused" "ask 'GET x .hidden' | grep -q ^ERR"
check "a pushed path is refused" "ask 'PUT x 5 ..%2F..%2Fevil' | grep -q ^ERR"
check "a pushed control character is refused" "ask 'PUT x 5 a%1B%5B2J' | grep -q ^ERR"
check "a number that overflows is refused" "ask 'PUT x 99999999999999999999999 a' | grep -q ^ERR"
check "a file larger than the disk is refused" "ask 'PUT x 999999999999999999 a' | grep -q ^ERR"
check "nonsense is refused" "ask 'HELLO' | grep -q ^ERR"

exec {s}<>"/dev/tcp/127.0.0.1/$BOB"
printf 'PUT Mallory 5 wrong.txt\n' >&"$s"
wait_until 5 "grep -q 'wants to send wrong.txt' $T/Bob.out"
type_in Bob 5; type_in Bob y
read -r -t 5 reply <&"$s"
printf 'GO\nhello0000000000000000000000000000000000000000000000000000000000000000\n' >&"$s"
read -r -t 5 reply <&"$s"
exec {s}>&-
check "a wrong checksum is refused" "[[ '$reply' == ERR* ]]"
check "and the file is thrown away" "[ ! -e $B/downloads/wrong.txt ]"

# The semaphore: three uploads at once, the fourth waits
head -c 200000000 /dev/zero >"$B/shared/huge.bin"
wait_until 10 "[ \$(children Bob) = 0 ]"
slot=()
for i in 1 2 3 4; do
    exec {s}<>"/dev/tcp/127.0.0.1/$BOB"
    printf 'GET client%s huge.bin\n' "$i" >&"$s"
    slot+=("$s")
    read -r -t 5 reply <&"$s"
    if [ "$i" -le 3 ]; then
        check "upload $i starts at once" "[[ '$reply' == OK* ]]"
    else
        check "upload 4 is told to wait" "[ '$reply' = WAIT ]"
    fi
done
check "each upload has its own process" "[ \$(children Bob) = 4 ]"
check "Bob still answers while uploads run" "ask 'LIST x' | grep -q '^OK'"

# Killing a process that holds a slot gives the slot back
victim=$(grep -oP 'child \K[0-9]+(?= took an upload slot)' "$B/activity.log" | tail -n 1)
kill -9 "$victim"
read -r -t 10 reply <&"${slot[3]}"
check "killing one upload lets the fourth start" "[[ '$reply' == OK* ]]"
soon "the killed child was reaped with waitpid()" "grep -q 'reaped child $victim, which was ended by signal 9' $B/activity.log"
check "no zombie is left" "! ps -o stat= --ppid ${PIDS[Bob]} | grep -q Z"
for s in "${slot[@]}"; do exec {s}>&-; done
soon "uploads end when the other side leaves" "[ \$(children Bob) = 0 ]"

# Quitting
check "a second copy on the same folder is refused" "! timeout 5 $BIN --dir $B --port 1 </dev/null >/dev/null 2>&1"
exec {s}<>"/dev/tcp/127.0.0.1/$BOB"
printf 'GET x huge.bin\n' >&"$s"
wait_until 5 "[ \$(children Bob) = 1 ]"
busy=$(pgrep -P "${PIDS[Bob]}")
type_in Bob 0
soon "Quit asks first while a file is moving" "grep -q 'Files are still moving' $T/Bob.out"
type_in Bob y
soon "Quit ends the program" "! kill -0 ${PIDS[Bob]} 2>/dev/null"
check "Quit ends its children" "! kill -0 $busy 2>/dev/null"
exec {s}>&-

exec {s}<>"/dev/tcp/127.0.0.1/$ALICE"
printf 'PUT x 5 a.txt\n' >&"$s"
wait_until 5 "[ \$(children Alice) = 1 ]"
busy=$(pgrep -P "${PIDS[Alice]}")
kill -9 "${PIDS[Alice]}"
soon "kill -9 on the parent ends its children too" "! kill -0 $busy 2>/dev/null"
exec {s}>&-
check "no temporary files are left" "[ -z \"\$(find $T -name '.part-*')\" ]"
check "no semaphore is left in /dev/shm" "! ls /dev/shm | grep -q lanshare"

echo
if [ "$failed" = 0 ]; then echo "All checks passed."; else
    echo "Some checks failed."
    if [ -n "${SHOW_OUTPUT:-}" ]; then tail -n 60 "$T"/*.out "$T"/*/activity.log; fi
fi
exit "$failed"
