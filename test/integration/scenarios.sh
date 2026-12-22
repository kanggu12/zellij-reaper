#!/usr/bin/env bash
# Integration scenarios, run inside a throwaway container by run.sh: real zellij
# sessions in every state the reaper judges, then plans and passes against them.
set -uo pipefail

Z=zellij
R=zellij-reaper
LOG="$HOME/.local/state/zellij-reaper/reaper.log"
pass=0
fail=0

# ok/no record one check; check runs a command as a check.
ok() { pass=$((pass + 1)); echo "  ok   $1"; }
no() { fail=$((fail + 1)); echo "  FAIL $1${2:+: $2}"; }
check() {
  local name=$1
  shift
  if "$@"; then
    ok "$name"
  else
    no "$name"
    # What the reaper saw, so a failure that only happens now and then can be
    # read afterwards instead of guessed at.
    echo "       plan: $($R plan --json 2>&1 | jq -c '[.sessions[] | {name, code}]' 2>/dev/null)"
    echo "       zellij lists: $($Z list-sessions -n 2>&1 | tr '\n' ';')"
    echo "       the last pass in the log:"
    awk '/=== reaper start/ { pass = "" } { pass = pass "         " $0 "\n" } END { printf "%s", pass }' "$LOG" 2>/dev/null
  fi
}

# The file name zellij keeps a session's socket and data under: the session's
# name, or since zellij 0.46 the id its session index has for that name. The
# index is read with sqlite3, a reader that is not the reaper's own. (No name
# here has a quote in it.)
file_of() {
  local id=""
  [ -f "$INDEX" ] && id=$(sqlite3 -readonly -cmd '.timeout 2000' "$INDEX" "SELECT COALESCE(id, name) FROM sessions WHERE name = '$1'" 2>/dev/null)
  echo "${id:-$1}"
}
# by_id says whether this zellij keeps its sessions by id.
by_id() { [ -f "$INDEX" ]; }

# The server of a session, found by the name it was started with: its command
# line ends in the file name the session had then, which start notes in SOCK
# and no rename changes.
declare -A SOCK
server_pid() { pgrep -f -- "--server .*/${SOCK[$1]:-$(file_of "$1")}\$" | head -1; }

# Wait until a session's server has a pane process.
wait_pane() {
  local p
  for _ in $(seq 100); do
    p=$(server_pid "$1")
    [ -n "$p" ] && [ -n "$(pgrep -P "$p")" ] && return 0
    sleep 0.1
  done
  echo "  (no pane appeared for $1)"
  return 1
}

# Move every pane terminal's last use of a session back in time.
age_ptys() {
  local p c t
  p=$(server_pid "$1")
  for c in $(pgrep -P "$p"); do
    t=$(readlink "/proc/$c/fd/0") && touch -d "$2" "$t"
  done
}

# Wait until zellij can reach a session. On a slow machine a session whose first
# pane has started can still answer "Session not found", which 0.43.1 does with
# exit status 0, so a command sent then is lost without a word and the scenario
# goes on with a session that is not what it thinks. This looks at the list, the
# same check that message comes from. It must not ask the session anything: on
# 0.43.1 an early list-clients stops the session from saving its layout, and it
# never shows as exited.
wait_reachable() {
  for _ in $(seq 100); do
    $Z list-sessions -n -s 2>/dev/null | grep -qxF "$1" && return 0
    sleep 0.1
  done
  echo "  (zellij does not list $1)"
  return 1
}

# Start a background session, optionally from a layout file.
start() {
  local try
  for try in 1 2; do
    # zellij's client waits for the new server's socket with no end: a server
    # that dies starting would hold the run forever.
    if [ -n "${2:-}" ]; then
      timeout 20 $Z --layout "$2" attach --create-background "$1" >/dev/null 2>&1
    else
      timeout 20 $Z attach --create-background "$1" >/dev/null 2>&1
    fi
    if wait_pane "$1" && wait_reachable "$1"; then
      SOCK[$1]=$(file_of "$1")
      return 0
    fi
    # zellij 0.45.1 can die starting a session while a client connects to
    # another one, and leave no pane: what it left goes, and it starts once
    # more.
    if [ "$try" = 1 ]; then
      echo "  (starting $1 again)"
      $Z kill-session "$1" >/dev/null 2>&1
      $Z delete-session "$1" --force >/dev/null 2>&1
    fi
  done
  return 1
}

# Whether a process whose command line holds $2 runs under the server of
# session $1. Two sessions can run the same program, so a match must have that
# server among its parents.
runs_in() {
  local server pid p
  server=$(server_pid "$1")
  [ -n "$server" ] || return 1
  for pid in $(pgrep -f -- "$2"); do
    p=$pid
    # Up the parents until the server, or the container's first process.
    while [ -n "$p" ] && [ "$p" -gt 1 ]; do
      [ "$p" = "$server" ] && return 0
      p=$(ps -o ppid= -p "$p" | tr -d ' ')
    done
  done
  return 1
}

# Run a program in a new pane of session $1 (zellij run's arguments after the
# first two), and wait until a process whose command line holds $2 runs under
# its server. zellij 0.43.1 once lost a run sent to a session it listed, with
# exit status 0: the session had no job, and the checks judged a session that
# was never set up. A run that starts nothing in ten seconds is sent once more.
run_pane() {
  local s=$1 needle=$2 try
  shift 2
  for try in 1 2; do
    $Z --session "$s" run "$@" >/dev/null 2>&1
    for _ in $(seq 100); do
      runs_in "$s" "$needle" && return 0
      sleep 0.1
    done
    echo "  (nothing runs $needle in $s after run $try)"
  done
  return 1
}

# How many clients the plan counts on one session.
clients_are() { [ "$($R plan --json | jq -r --arg n "$1" '.sessions[] | select(.name==$n) | .clients')" = "$2" ]; }
# How many clients zellij itself lists on one.
clients_on() { $Z --session "$1" action list-clients 2>/dev/null | tail -n +2 | grep -c .; }

# What the plan says about one session: its code, or "absent".
code() { $R plan --json | jq -r --arg n "$1" '(.sessions[] | select(.name==$n) | .code) // "absent"'; }
# is_code compares one reading of the plan, and shows that reading on failure.
is_code() {
  local entry absent='{"code":"absent"}'
  entry=$($R plan --json | jq -c --arg n "$1" '.sessions[] | select(.name==$n) | {code, reason}')
  # The default sits in a variable: a "}" written inside ${entry:-...} ends
  # the expansion early and leaves a stray "}" that jq fails on.
  [ "$(jq -r .code <<<"${entry:-$absent}")" = "$2" ] || {
    echo "       $1: ${entry:-absent}, want $2"
    return 1
  }
}
listed() { $Z list-sessions -n -s 2>/dev/null | grep -qxF "$1"; }
# listed_any says whether one of the names is listed.
listed_any() {
  local n
  for n; do listed "$n" && return 0; done
  return 1
}
gone() { ! listed "$1"; }
# still_listed says a session that must stay is listed, asking zellij up to
# three times: right after a server is stopped, zellij 0.43.1's list-sessions
# once left out a session that ran on, and listed it again a moment later. A
# session that went is not listed any of the three times.
still_listed() {
  local _
  for _ in 1 2 3; do
    listed "$1" && return 0
    sleep 0.5
  done
  return 1
}

# Delete a session and wait for it to leave the list, as a pass does. A server caught
# saving its layout writes that data back as it stops, and the session lists as exited.
delete_it() {
  $Z delete-session "$1" --force >/dev/null 2>&1 || return 1
  for _ in $(seq 50); do
    case "$($Z list-sessions -n 2>/dev/null | awk -v n="$1" '$1 == n { print (/EXITED/ ? "exited" : "running") }')" in
      "") return 0 ;;
      exited)
        $Z delete-session "$1" >/dev/null 2>&1
        return
        ;;
    esac
    sleep 0.1
  done
  return 1
}

# Rename a session and wait for zellij to list the new name. The command returns
# before the server has acted, and on a slow machine a session that has only just
# started can answer "not found" for a moment, so it is asked again until the name
# is listed. A pass does the same: a rename that fails is tried on the next pass.
rename_to() {
  for _ in $(seq 30); do
    $Z --session "$1" action rename-session "$2" >/dev/null 2>&1
    for _ in 1 2 3 4 5; do
      listed "$2" && return 0
      sleep 0.1
    done
  done
  echo "  (zellij does not list $2 after renaming $1)"
  return 1
}

# Wait for a pane's title to reach zellij's metadata file, where a pass reads it.
wait_title() {
  for _ in $(seq 90); do
    grep -q "title \"$2\"" "$INFO/$(file_of "$1")/session-metadata.kdl" 2>/dev/null && return 0
    sleep 1
  done
  return 1
}
# Wait until zellij has written the metadata of the session it lists under a
# name that matches $1. A rename moves a session's files and zellij writes them
# again a moment later: a pass in between finds no pane title to name the
# session after, and names it at the next pass (zellij 0.45.1 had written none
# two seconds after a rename once).
wait_meta_of() {
  local name
  for _ in $(seq 90); do
    name=$($Z list-sessions -n -s 2>/dev/null | grep -E "$1" | head -1)
    [ -n "$name" ] && grep -q 'title "' "$INFO/$(file_of "$name")/session-metadata.kdl" 2>/dev/null && return 0
    sleep 1
  done
  echo "  (zellij wrote no metadata for a session named like $1)"
  return 1
}
# titled waits for the title of each session given: a session, its title, and
# so on in pairs.
titled() {
  while [ $# -ge 2 ]; do
    wait_title "$1" "$2" || {
      echo "       no title \"$2\" in the metadata of $1"
      return 1
    }
    shift 2
  done
}

ver=$($Z --version | awk '{print $2}')
echo "zellij $ver"
# zellij 0.43 and earlier name their data directory after the version.
case "$ver" in
  0.[0-3][0-9].* | 0.4[0-3].*) data=$ver ;;
  *) data=contract_version_1 ;;
esac
INFO=~/.cache/zellij/$data/session_info
# zellij 0.46 and later keep an index of their sessions here; before that
# there is no such file.
INDEX=~/.cache/zellij/$data/session_index.sqlite

# Settings for the scenarios: serialize every second so an exited session can
# be resurrected (and so listed as EXITED) soon after it starts.
mkdir -p ~/.config/zellij ~/.config/zellij-reaper
printf 'serialization_interval 1\nshow_startup_tips false\nshow_release_notes false\n' >~/.config/zellij/config.kdl
cat >~/.config/zellij-reaper/config.toml <<'EOF'
idle_after = "1h"
exited_after = "3d"
protect_commands = ["claude"]
EOF
# A stand-in coding agent: a program named claude that stays running, or with
# --exit ends at once, as an agent a person quits. The $1 is the stand-in's.
# shellcheck disable=SC2016
printf '#!/bin/sh\n[ "$1" = --exit ] && exit 0\nsleep 100000\n' >/usr/local/sbin/claude
chmod +x /usr/local/sbin/claude
# A named command pane: busy (so the forced pass keeps it) and informative.
printf 'layout {\n    cwd "/srv/web-app"\n    pane name="build watcher" command="sleep" {\n        args "100000"\n    }\n}\n' >/tmp/named.kdl
mkdir -p /srv/web-app

echo "-- nothing to do"
check "a pass with no sessions succeeds" $R run --quiet
check "and logs 'no sessions'" grep -q '] no sessions$' "$LOG"
check "plan --json lists nothing" test "$($R plan --json | jq '.sessions | length')" = 0

echo "-- sessions in every state"
# A name zellij picks itself on this release, which a pass further down replaces:
# the whole way from zellij making a name up to a better one. The picked name is only
# one word pair of thousands, so run.sh compares the full word lists. zellij picks one
# only when no session is running, so this comes first, and it runs something so the
# forced pass keeps it. The scenarios below start sessions under a few such names of
# their own, so a pick among those is made again.
reserved=' quiet-mouse adept-magpie kind-viola rusty-pepper brave-peach glowing-duck lucky-duck kind-panda wise-yak brave-yak chatty-cactus curious-crab '
mkdir -p /srv/own-pick
own=""
for _ in 1 2 3 4 5; do
  (cd /srv/own-pick && $Z attach --create-background >/dev/null 2>&1)
  own=""
  for _ in $(seq 100); do
    own=$($Z list-sessions -n -s 2>/dev/null | head -1)
    [ -n "$own" ] && break
    sleep 0.1
  done
  [[ "$reserved" == *" $own "* ]] || break
  $Z delete-session "$own" --force >/dev/null 2>&1
done
check "zellij picks a name" test -n "$own"
wait_pane "$own" && wait_reachable "$own" && run_pane "$own" 'sleep 99996' -- sleep 99996
# Started first: the auto_rename scenario needs its metadata settled.
start named /tmp/named.kdl
start idle-old && age_ptys idle-old '-3 hours'
start idle-new
start shell-busy && run_pane shell-busy 'sleep 100000' -- bash -c 'sleep 100000; true'
start cmd-pane && run_pane cmd-pane 'sleep 99999' -- sleep 99999
start agent && run_pane agent claude -- claude
# Jobs whose input is not the terminal: still panes, and busy.
start nohup-job && run_pane nohup-job 'sleep 99998' -- nohup sleep 99998
start redirected && run_pane redirected 'sleep 99997' -- sh -c 'exec sleep 99997 </dev/null'
start attached && { script -qfec "$Z attach attached" /dev/null >/dev/null 2>&1 & }
start keepme && age_ptys keepme '-3 hours'
start first && rename_to first second
# Age it under its first name: a rename leaves the server's command line
# alone, so server_pid knows a session by the name start was given. (The
# reaper itself finds the server through the socket file, which a rename
# follows, or since zellij 0.46 through the id, which a rename leaves alone.)
age_ptys first '-3 hours'
for s in exited-old exited-new; do
  # A second pane makes zellij save the layout, which resurrection needs.
  start "$s" && run_pane "$s" 'sleep 5000' -- sleep 5000
done
# zellij lists an exited session only once it has saved a layout, which takes
# longer on a slow machine than any fixed wait here would allow for.
wait_saved() {
  for _ in $(seq 300); do
    grep -q 'sleep' "$INFO/$(file_of "$1")/session-layout.kdl" 2>/dev/null && return 0
    sleep 0.1
  done
  echo "  (zellij saved no layout for $1)"
  return 1
}
wait_exited() {
  for _ in $(seq 300); do
    $Z list-sessions -n 2>/dev/null | grep -q "^$1 .*EXITED" && return 0
    sleep 0.1
  done
  echo "  (zellij does not list $1 as exited)"
  return 1
}
for s in exited-old exited-new; do wait_saved "$s"; done
for s in exited-old exited-new; do kill -9 "$(server_pid "$s")"; done
for s in exited-old exited-new; do wait_exited "$s"; done
touch -d '-4 days' "$INFO/$(file_of exited-old)"/*
# A newer zellij that ran here once left its own data folder, with files of
# the same names written just now. The folder the running servers' sockets
# are in is this zellij's; read from the newer one, exited-old would read as
# exited a moment ago, and every other session as having no files.
case "$data" in
  contract_version_*)
    stale=~/.cache/zellij/contract_version_9/session_info/$(file_of exited-old)
    mkdir -p "$stale"
    printf 'layout {\n}\n' >"$stale/session-layout.kdl"
    printf 'name "exited-old"\n' >"$stale/session-metadata.kdl"
    ;;
esac
# Busy panes need their programs started before the terminals are aged.
age_ptys shell-busy '-3 hours'
age_ptys cmd-pane '-3 hours'
age_ptys agent '-3 hours'
age_ptys nohup-job '-3 hours'
age_ptys redirected '-3 hours'
$R protect keepme >/dev/null

echo "-- the plan"
check "idle for 3h is reaped" is_code idle-old idle-old
check "idle for a moment waits" is_code idle-new idle-recent
check "a command under the shell keeps it" is_code shell-busy busy
check "a command pane keeps it" is_code cmd-pane busy
check "a protected program keeps it" is_code agent protected-command
check "a job under nohup keeps it" is_code nohup-job busy
check "a job with its input redirected keeps it" is_code redirected busy
check "an attached client keeps it" is_code attached attached
check "it counts one client" clients_are attached 1
check "the protected list keeps it" is_code keepme protected-name
check "a renamed session is matched to its server" is_code second idle-old
check "exited 4 days ago is reaped" is_code exited-old exited-old
check "exited just now waits" is_code exited-new exited-recent
check "a busy pane names its command" sh -c "$R plan --json | jq -e '.sessions[] | select(.name==\"cmd-pane\") | .reason | contains(\"sleep 99999\")' >/dev/null"

echo "-- a dry run changes nothing"
check "dry run succeeds" env ZELLIJ_REAPER_DRY_RUN=1 $R run --quiet
check "every session is still there" sh -c "for s in idle-old second exited-old; do $Z list-sessions -n -s | grep -qxF \$s || exit 1; done"
check "the log says what it would do" grep -q 'DRY_RUN: would run: zellij delete-session idle-old --force' "$LOG"
# An exited session goes without --force: zellij refuses one brought back
# meanwhile, where --force would end it with its client attached.
check "an exited session would go without --force" grep -q 'DRY_RUN: would run: zellij delete-session exited-old$' "$LOG"

echo "-- a pass"
check "a pass succeeds" $R run --quiet
check "the idle session is gone" gone idle-old
check "the renamed idle session is gone" gone second
check "the old exited session is gone" gone exited-old
for s in idle-new shell-busy cmd-pane agent nohup-job redirected attached keepme exited-new; do
  check "$s is kept" listed "$s"
done
check "deletions are logged" grep -q '  -> deleted: idle-old' "$LOG"
# zellij took the delete without --force: the session is gone, above, and
# nothing failed.
check "the exited session's delete went through" grep -q '  -> deleted: exited-old$' "$LOG"
check "no delete failed" sh -c "! grep -q -- '-> FAILED' '$LOG'"

echo "-- a second terminal on a session"
{ script -qfec "$Z attach attached" /dev/null >/dev/null 2>&1 & }
sleep 2
check "the plan counts both clients" clients_are attached 2
check "the session is still kept" is_code attached attached

echo "-- a forced pass skips the waits only"
check "a forced pass succeeds" $R run --force --quiet
check "the recent idle session is gone" gone idle-new
check "the recent exited session is gone" gone exited-new
for s in shell-busy cmd-pane agent attached keepme named; do
  check "$s is still kept" listed "$s"
done

echo "-- a protected program that ended"
# An agent typed at a shell, then quit. zellij saved the layout while it ran,
# naming it, and saves none of a session down to one plain shell, so the file
# can name it long after. Nothing runs: the session waits like any idle one.
start agent-quit
# zellij types into the pane a client looks at: a session with no client takes
# no keys. The client is not asked about (list-clients on 0.43.1 can stop a
# session saving its layout), only given the time the attached scenario gives.
{ script -qfec "$Z attach agent-quit" /dev/null >/dev/null 2>&1 & }
quit_client=$!
sleep 2
# Typed once more if the first keys found no client yet.
for _ in 1 2; do
  $Z --session agent-quit action write-chars 'claude' >/dev/null 2>&1
  $Z --session agent-quit action write 13 >/dev/null 2>&1
  for _ in $(seq 50); do runs_in agent-quit claude && break; sleep 0.1; done
  runs_in agent-quit claude && break
done
check "the agent runs at the shell" runs_in agent-quit claude
for _ in $(seq 100); do grep -q claude "$INFO/$(file_of agent-quit)/session-layout.kdl" 2>/dev/null && break; sleep 0.1; done
check "zellij saves the layout naming it" grep -q claude "$INFO/$(file_of agent-quit)/session-layout.kdl"
# Ctrl+C at the terminal ends it, as quitting would; then the client leaves.
$Z --session agent-quit action write 3 >/dev/null 2>&1
agent_gone() { ! runs_in agent-quit claude; }
for _ in $(seq 100); do agent_gone && break; sleep 0.1; done
check "the agent has quit" agent_gone
kill "$quit_client" 2>/dev/null
for _ in $(seq 50); do [ "$(code agent-quit)" != attached ] && break; sleep 0.1; done
# Three saves at one a second: whatever zellij does with the file, it has done.
# The file must still name the agent, or the check below proves nothing.
sleep 3
check "the layout still names the agent that quit" grep -q claude "$INFO/$(file_of agent-quit)/session-layout.kdl"
age_ptys agent-quit '-3 hours'
check "an agent that quit keeps it no longer" is_code agent-quit idle-old
# A command pane whose agent ended: zellij holds the pane to run it again on
# Enter, with no process left, so only the layout says what it runs. The run
# is sent once more if nothing came of it (0.43.1 has lost one).
start held-agent
for _ in 1 2; do
  $Z --session held-agent run -- claude --exit >/dev/null 2>&1
  for _ in $(seq 100); do grep -q 'exited true' "$INFO/$(file_of held-agent)/session-metadata.kdl" 2>/dev/null && break; sleep 0.1; done
  grep -q 'exited true' "$INFO/$(file_of held-agent)/session-metadata.kdl" 2>/dev/null && break
done
check "zellij marks the command pane as ended" grep -q 'exited true' "$INFO/$(file_of held-agent)/session-metadata.kdl"
for _ in $(seq 100); do grep -q claude "$INFO/$(file_of held-agent)/session-layout.kdl" 2>/dev/null && break; sleep 0.1; done
age_ptys held-agent '-3 hours'
check "an ended agent's command pane keeps it" is_code held-agent protected-command
# A command pane that waits for its first run, as a layout's start_suspended
# pane does and as the agent of a session zellij brought back does.
printf 'layout {\n    pane\n    pane command="claude" start_suspended=true {\n        args "--resume"\n    }\n}\n' >/tmp/suspended.kdl
start agent-waits /tmp/suspended.kdl
for _ in $(seq 100); do grep -q 'is_held true' "$INFO/$(file_of agent-waits)/session-metadata.kdl" 2>/dev/null && break; sleep 0.1; done
check "zellij holds the command pane before its first run" grep -q 'is_held true' "$INFO/$(file_of agent-waits)/session-metadata.kdl"
# The layout comes a moment after the metadata; until then nothing names the agent.
for _ in $(seq 100); do grep -q claude "$INFO/$(file_of agent-waits)/session-layout.kdl" 2>/dev/null && break; sleep 0.1; done
check "zellij saves the waiting pane's layout" grep -q claude "$INFO/$(file_of agent-waits)/session-layout.kdl"
age_ptys agent-waits '-3 hours'
check "an agent waiting for its first run keeps it" is_code agent-waits protected-command
for s in agent-quit held-agent agent-waits; do delete_it "$s"; done

echo "-- auto_rename"
# Sessions zellij could have named, showing something to be named after: a title,
# one with a dot in it, the same title twice, a long title, one with words in other
# scripts, and a shell whose title says nothing, working in a directory that does.
# And one a person named.
pane_layout() { printf 'layout {\n    pane name="%s" command="sleep" {\n        args "100000"\n    }\n}\n' "$1" >"$2"; }
pane_layout 'build watcher' /tmp/watcher.kdl
pane_layout 'same title' /tmp/same.kdl
pane_layout 'notes v1.2.md' /tmp/dotted.kdl
pane_layout 'notes from the long planning meeting about the next release' /tmp/long.kdl
pane_layout 'Déploiement prod 本番' /tmp/scripts.kdl
mkdir -p /srv/api
start quiet-mouse /tmp/watcher.kdl
start adept-magpie /tmp/same.kdl
start kind-viola /tmp/same.kdl
start rusty-pepper /tmp/dotted.kdl
start brave-peach /tmp/long.kdl
start wise-yak /tmp/scripts.kdl
(cd /srv/api && start glowing-duck)
# A stamped name from an earlier version, which gave those by renaming. And names
# people chose, by starting a session or by renaming one: plain, two words from
# zellij's lists, and two in the shape of a stamp.
start old-title /tmp/watcher.kdl && rename_to old-title old-title_1104-0931
start my-project /tmp/watcher.kdl
start hand-picked /tmp/watcher.kdl && rename_to hand-picked lucky-duck
start yearly /tmp/watcher.kdl && rename_to yearly report_2025-2026
start started_1104-0931 /tmp/watcher.kdl
# A name zellij could have made up, which someone kept with r and Enter.
start kind-panda /tmp/watcher.kdl && printf 'kind-panda\n' >>~/.local/state/zellij-reaper/kept
# zellij's words typed as a name, on a session whose first pane has closed since:
# a pane opened after the rename has the new name in its environment, so only the
# server still says what the session started under.
start hand-later && rename_to hand-later brave-yak
# Someone is attached while its panes change. With nobody attached, zellij 0.43.1
# ends a session once the panes it had are closed, whatever `run` has opened in it
# since, renamed or not.
{ script -qfec "$Z attach brave-yak" /dev/null >/dev/null 2>&1 & }
visitor=$!
for _ in $(seq 100); do
  [ "$(clients_on brave-yak)" = 1 ] && break
  sleep 0.1
done
# The server's command line still has the name the session started under
# (none if it did not start: server_pid then looks the new name up).
SOCK[brave-yak]=${SOCK[hand-later]:-}
run_pane brave-yak 'sleep 99994' --name 'build watcher' -- sleep 99994
hand_later=$(server_pid hand-later)
# The first pane's shell is the server's oldest child. It is told by its pid:
# a run that came late as well as again leaves two panes running the job.
first_pane=$(pgrep -P "$hand_later" | head -1)
kill -9 "$first_pane"
# Gone once zellij has waited for it.
pid_gone() { [ -n "$1" ] && ! kill -0 "$1" 2>/dev/null; }
for _ in $(seq 50); do
  pid_gone "$first_pane" && break
  sleep 0.1
done
# Then the visitor's terminal closes, so that only the name can keep the session
# from a rename.
kill "$visitor"
for _ in $(seq 100); do
  [ "$(clients_on brave-yak)" = 0 ] && break
  sleep 0.1
done
check "its first pane is gone" pid_gone "$first_pane"
check "and the pane run opened runs on" runs_in brave-yak 'sleep 99994'
check "and nobody is attached to it" test "$(clients_on brave-yak)" = 0
check "the titles reach the metadata" titled quiet-mouse 'build watcher' adept-magpie 'same title' kind-viola 'same title' \
  rusty-pepper 'notes v1.2.md' brave-peach 'notes from the long planning meeting about the next release' \
  wise-yak 'Déploiement prod 本番' my-project 'build watcher' old-title_1104-0931 'build watcher' \
  lucky-duck 'build watcher' report_2025-2026 'build watcher' started_1104-0931 'build watcher' \
  kind-panda 'build watcher' brave-yak 'build watcher'
check "a pass with auto_rename succeeds" env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --quiet
check "a made-up name goes" gone quiet-mouse
check "a session is named after its pane" listed build-watcher
check "a name someone chose stays" listed my-project
check "zellij's words given by hand stay" listed lucky-duck
check "and stay once the first pane has closed" listed brave-yak
check "a name in the shape of a stamp stays" listed report_2025-2026
check "a stamped name a session started under stays" listed started_1104-0931
check "a name someone kept stays" listed kind-panda
# The versions that stamped names by renaming never saw a session kept by id,
# so a stamp on one was typed, and stays.
if by_id; then
  check "a stamp typed on a session kept by id stays" listed old-title_1104-0931
else
  check "the stamp of an earlier version goes" gone old-title_1104-0931
fi
check "a dot stays in a word" listed notes-v1.2.md
check "a name with a dot still reaches its server" $Z --session notes-v1.2.md action list-clients
check "a shell is named after its directory" listed api
check "the same title takes a tail" sh -c "$Z list-sessions -n -s | grep -qxF same-title && $Z list-sessions -n -s | grep -qxF same-title-2"
long_name='notes-from-the-long-planning'
check "a long title is cut at a word" listed "$long_name"
check "a cut name still reaches its server" $Z --session "$long_name" action list-clients
check "words in other scripts are left out" listed prod
check "a name zellij picked itself goes" gone "$own"
check "and the session is named after what it runs, where" listed own-pick-sleep-99996
check "the names given are remembered" grep -qxF build-watcher ~/.local/state/zellij-reaper/named

renames() { grep -c -- '-> renamed:' "$LOG"; }
before=$(renames)
check "a second pass succeeds" env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --quiet
check "and renames nothing" test "$(renames)" = "$before"
check "the names stay" sh -c "$Z list-sessions -n -s | grep -qxF same-title-2 && $Z list-sessions -n -s | grep -qxF my-project"

# The list of given names holds names, not sessions. Someone starts a session under
# a name a pass gave to a session now gone, before any pass has cleared it.
check "a session a pass named can be deleted" delete_it build-watcher
check "and that name is free" gone build-watcher
pane_layout 'my own work' /tmp/own.kdl
start build-watcher /tmp/own.kdl
check "the new session's title reaches the metadata" titled build-watcher 'my own work'
check "its name is on the list from the one before" grep -qxF build-watcher ~/.local/state/zellij-reaper/named
check "a pass after that succeeds" env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --quiet
check "a session started under a name a pass gave keeps it" listed build-watcher

check "zellij deletes a name with a dot" delete_it notes-v1.2.md
check "and it is gone" gone notes-v1.2.md

# zellij remembers the names a session has had and refuses them, so a session
# that goes back to a name it had before takes a tail. Its name then stays.
check "a stamp can be asked for" env ZELLIJ_REAPER_AUTO_RENAME=1 ZELLIJ_REAPER_AUTO_RENAME_STAMP=date $R run --quiet
check "the name ends in the day of last use" sh -c "$Z list-sessions -n -s | grep -Eq '^api_[0-9]{4}\$'"
check "a stamp leaves a chosen name alone" listed my-project
wait_meta_of '^api_[0-9]{4}$'
check "the minute can be asked for" env ZELLIJ_REAPER_AUTO_RENAME=1 ZELLIJ_REAPER_AUTO_RENAME_STAMP=time $R run --quiet
check "the name ends in its minute" sh -c "$Z list-sessions -n -s | grep -Eq '^api_[0-9]{4}-[0-9]{4}\$'"
wait_meta_of '^api_[0-9]{4}-[0-9]{4}$'
check "without a stamp the name comes back" env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --quiet
check "and the stamp is gone" sh -c "$Z list-sessions -n -s | grep -Eq '^api(-[0-9]+)?\$'"
before=$(renames)
check "one more pass succeeds" env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --quiet
check "and leaves that name alone" test "$(renames)" = "$before"

echo "-- auto_rename_attached"
# A session someone works in: a pass renames it too, unless told to wait until
# nobody is attached, and its client stays through the rename.
pane_layout 'review the draft' /tmp/review.kdl
start quiet-magpie /tmp/review.kdl
{ script -qfec "$Z attach quiet-magpie" /dev/null >/dev/null 2>&1 & }
sleep 2
check "its title reaches the metadata" titled quiet-magpie 'review the draft'
check "a client is attached to it" clients_are quiet-magpie 1
check "a pass that waits for nobody attached succeeds" env ZELLIJ_REAPER_AUTO_RENAME=1 ZELLIJ_REAPER_AUTO_RENAME_ATTACHED=0 $R run --quiet
check "and the attached session keeps its name" listed quiet-magpie
check "a pass with auto_rename succeeds" env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --quiet
check "an attached session is named after its pane" listed review-the-draft
check "and its client is still attached" clients_are review-the-draft 1

echo "-- the names pass, keep-name, here and the hook"
pane_layout 'plan the launch' /tmp/launch.kdl
start wise-panda /tmp/launch.kdl
check "its title reaches the metadata" titled wise-panda 'plan the launch'
names_lines() { grep -c -- '=== names start' "$LOG"; }
before=$(names_lines)
check "a names pass without auto_rename succeeds" $R run --names-only --quiet
check "and writes nothing" test "$(names_lines)" = "$before"
check "keep-name keeps a running session's name" $R keep-name wise-panda
check "keep-name lists it" sh -c "$R keep-name | grep -qxF wise-panda"
check "a names pass succeeds" env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --names-only --quiet
check "and leaves a kept name alone" listed wise-panda
check "forget-name lets it go" $R forget-name wise-panda
check "a names pass after that succeeds" env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --names-only --quiet
check "the session is named after its pane" listed plan-the-launch
check "the names pass says so in the log" sh -c "grep -q -- '-> renamed: wise-panda → plan-the-launch' '$LOG' && grep -q '=== names end (1 renamed) ===' '$LOG'"

# A pane opened before a rename: here gives the new name, and with it a zellij
# command returns, where the pane's own ZELLIJ_SESSION_NAME would wait.
start adept-peach
# shellcheck disable=SC2016 # expanded in the pane, not here
run_pane adept-peach go-here -- bash -c 'while [ ! -e /tmp/go-here ]; do sleep 0.1; done
  zellij-reaper here >/tmp/here.out 2>&1; echo "rc=$?" >>/tmp/here.out
  ZELLIJ_SESSION_NAME=$(zellij-reaper here) timeout 6 zellij action list-clients >/dev/null 2>&1; echo "cmd=$?" >>/tmp/here.out
  eval "$(zellij-reaper shell-hook bash)"; ZELLIJ_SESSION_NAME=adept-peach; false; __zellij_reaper_here
  echo "hook=$? $ZELLIJ_SESSION_NAME" >>/tmp/here.out'
sleep 1
rename_to adept-peach peach-renamed
touch /tmp/go-here
for _ in $(seq 60); do grep -q '^hook=' /tmp/here.out 2>/dev/null && break; sleep 0.25; done
check "here gives the name the session has now" grep -qx 'peach-renamed' /tmp/here.out
check "a zellij command under that name returns" grep -qx 'cmd=0' /tmp/here.out
check "the bash hook sets it and keeps the last status" grep -qx 'hook=1 peach-renamed' /tmp/here.out

echo "-- Enter in the dashboard"
# The dashboard runs in the only pane of a session someone is attached to;
# that client presses the keys, so it is the client switch-session moves.
printf 'layout {\n    pane command="zellij-reaper" {\n        args "tui"\n    }\n}\n' >/tmp/dash.kdl
attach_typing() { # session fifo
  mkfifo "$2"
  { script -qfec "stty cols 120 rows 40; $Z attach $1" /dev/null <"$2" >/dev/null 2>&1 & }
}
# screen dumps what a session's focused pane shows to /tmp/screen.txt
# (0.43 takes the path as an argument, later releases as --path).
screen() { $Z --session "$1" action dump-screen --path /tmp/screen.txt >/dev/null 2>&1 || $Z --session "$1" action dump-screen /tmp/screen.txt >/dev/null 2>&1; }
# shows waits until a session's pane shows a text.
shows() {
  for _ in $(seq 60); do
    screen "$1" && grep -q "$2" /tmp/screen.txt && return 0
    sleep 0.25
  done
  return 1
}
v=$($Z --version | awk '{print $2}')
for round in plain renamed; do
  from=dash-$round to=goal-$round
  start "$from" /tmp/dash.kdl && start "$to"
  attach_typing "$from" "/tmp/keys-$round"
  exec 7>"/tmp/keys-$round"
  sleep 3
  # The dashboard's own session renamed after it started: its pane still
  # has the old name in ZELLIJ_SESSION_NAME.
  if [ $round = renamed ]; then rename_to "$from" "$from-x"; from=$from-x; sleep 1; fi
  # A zellij with no settings asks which keys to use on an attach; that
  # question would take the keys meant for the dashboard, so it is answered.
  if screen "$from" && grep -q 'Which do you prefer' /tmp/screen.txt; then printf '\r' >&7; fi
  check "the dashboard shows ($round)" shows "$from" 'NEXT PASS'
  printf '/%s\r' "$to" >&7
  check "the filter leaves the target selected ($round)" shows "$from" "● $to"
  sleep 1
  printf '\r' >&7
  for _ in $(seq 40); do [ "$(clients_on "$to")" = 1 ] && break; sleep 0.25; done
  case $v in
    0.43.*)
      check "zellij $v cannot switch, and the client stays ($round)" test "$(clients_on "$from")" = 1
      check "the dashboard says what to do instead ($round)" shows "$from" 'cannot switch sessions' ;;
    *) check "Enter moves the client to the session ($round)" test "$(clients_on "$to")" = 1 ;;
  esac
  exec 7>&-
  # The dashboard reads the sessions every few seconds. zellij 0.45.1 can die
  # starting when a client connects and leaves before it is up, so a dashboard
  # left running here can stall a later start.
  $Z kill-session "$from" >/dev/null 2>&1
done

echo "-- recover"
start first2 && rename_to first2 second2
# A session whose name is too long for a socket: its saved layout makes zellij
# keep it and list it, but it can never be reached.
info=$INFO
long=$(printf 'x%.0s' $(seq 1 120))
mkdir -p "$info/$long"
printf 'layout {\n    pane\n}\n' >"$info/$long/session-layout.kdl"
printf 'name "%s"\n' "$long" >"$info/$long/session-metadata.kdl"
sleep 1
check "zellij lists the broken session" listed "$long"
check "recover --aggressive --dry-run finds no orphan" sh -c "$R recover --aggressive --dry-run | grep -q 'every server serves a socket file'"
check "recover repairs the long name" $R recover
check "its directory is gone" test ! -d "$INFO/$long"
# zellij deletes it when it can; what it leaves behind is removed after.
check "and the log says so" grep -Eq "\] $long :: recover: (deleted with zellij|removed $INFO/$long)\$" "$LOG"
check "the renamed session survives" listed second2

echo "-- recover --aggressive keeps servers somebody uses"
# Servers whose socket file is gone: zellij can no longer reach them, but a
# client attached before stays connected, and a pane can still be busy.
# sock_of is a session's socket file: in the directory on its server's command
# line, under the file name the session has now. Before ids a rename moves the
# file, and the command line keeps the path the server started with.
sock_of() {
  local at
  at=$(tr '\0' '\n' <"/proc/$(server_pid "$1")/cmdline" | sed -n '/^--server$/{n;p;}')
  echo "$(dirname "$at")/$(file_of "${2:-$1}")"
}
running() { [ -n "$(server_pid "$1")" ]; }
stopped() { sleep 1; [ -z "$(server_pid "$1")" ]; }
# The client is attached before the next session starts: on a slow machine it
# once never came to be, and the server was rightly stopped as one nobody uses.
start orph-client
for _ in 1 2 3; do
  { script -qfec "$Z attach orph-client" /dev/null >/dev/null 2>&1 & }
  for _ in $(seq 50); do [ "$(clients_on orph-client)" -ge 1 ] && break 2; sleep 0.1; done
  echo "  (attaching to orph-client again)"
done
start orph-busy && run_pane orph-busy 'sleep 99999' -- sleep 99999
start orph-idle
# One renamed since it started, and busy.
start orph-first && rename_to orph-first orph-now && SOCK[orph-now]=${SOCK[orph-first]:-} &&
  run_pane orph-now 'sleep 99993' -- sleep 99993
sleep 3
for s in orph-client orph-busy orph-idle; do rm -f "$(sock_of "$s")"; done
rm -f "$(sock_of orph-first orph-now)"
check "the dry run sees every server without its file" test "$($R recover --aggressive --dry-run | grep -c 'serves no socket file')" = 4
if by_id; then
  # zellij's index still has the name of a session it keeps by id.
  check "the dry run says why a server is kept" sh -c "$R recover --aggressive --dry-run | grep -q '(name: orph-client), kept: client attached'"
  check "and knows a renamed session by the name it has now" sh -c "$R recover --aggressive --dry-run | grep -q '(name: orph-now), kept: running in a pane'"
else
  # Before ids only the server's command line names it: the name it started under.
  check "the dry run says why a server is kept" sh -c "$R recover --aggressive --dry-run | grep -q '(first name: orph-client), kept: client attached'"
  check "and knows a renamed session by the name it started under" sh -c "$R recover --aggressive --dry-run | grep -q '(first name: orph-first), kept: running in a pane'"
fi
check "recover --aggressive succeeds" $R recover --aggressive
check "the server with a client is kept" running orph-client
check "the server with a busy pane is kept" running orph-busy
check "the renamed server with a busy pane is kept" running orph-first
check "the idle orphan is stopped" stopped orph-idle
check "the log names the server it stopped" grep -Eq '\] pid [0-9]+ \((first name|name): orph-idle\) :: recover: stopped orphan server' "$LOG"
check "a healthy session is untouched" still_listed keepme

echo "-- the other commands"
check "doctor reports zellij" sh -c "$R doctor | grep -q 'zellij $($Z --version | awk '{print $2}')'"
check "doctor says how the last pass went" sh -c "$R doctor | grep -Eq '✓ last pass [0-9: -]+ \([0-9a-z ]+ ago\): [0-9]+ reaped, [0-9]+ kept'"
# The name is drawn in two colors: look for it with the colors taken out.
check "the dashboard renders a frame" sh -c "$R tui --snapshot 120x30 | sed 's/\x1b\[[0-9;]*m//g' | grep -q zellij-reaper"
check "logs prints the log" sh -c "$R logs -n 50 | grep -q 'reaper end'"
check "config show lists the file" sh -c "$R config show | grep -Eq 'idle_after += \"1h\"'"
# Settings that do not parse stop every command that needs them, but not the
# one somebody reaches for to switch the reaper off.
printf 'idle_after = = "1h"\n' >/tmp/broken.toml
check "a command stops at settings that do not parse" sh -c "! ZELLIJ_REAPER_CONFIG=/tmp/broken.toml $R plan >/dev/null 2>&1"
check "uninstall runs all the same" env ZELLIJ_REAPER_CONFIG=/tmp/broken.toml $R uninstall

echo "-- a copy zellij leaves under an old name"
# zellij moves a renamed session's files to the new name, then tells the job
# that writes them every second: a write in between makes the old name's
# folder again, which zellij lists as an exited session, a second copy for
# attach to bring back. That happens by chance, about once in some hundreds
# of renames, so the zellij here writes such a copy after every rename, as
# that job does: the files written anew, half a second after the rename and
# after the rename has returned, so the copy is as new as zellij's would be.
# A zellij that keeps its sessions by id moves no files on a rename.
if by_id; then
  echo "  (not on a zellij that keeps its sessions by id)"
else
  # The lines are the wrapper's own, its $ signs for it to expand.
  # shellcheck disable=SC2016
  printf '%s\n' '#!/bin/sh' \
    '# zellij whose rename always leaves a copy of the session under the old name.' \
    "info='$INFO'" \
    'zellij "$@" || exit' \
    '[ "$1" = --session ] && [ "$3" = action ] && [ "$4" = rename-session ] || exit 0' \
    '(' \
    '  for _ in $(seq 50); do [ -d "$info/$5" ] && break; sleep 0.02; done' \
    '  sleep 0.5' \
    '  mkdir "$info/$2" && cp "$info/$5"/* "$info/$2"/' \
    ') </dev/null >/dev/null 2>&1 &' >/usr/local/bin/zellij-leftover
  chmod +x /usr/local/bin/zellij-leftover
  start chatty-cactus /tmp/watcher.kdl && wait_title chatty-cactus 'build watcher'
  # zellij lists an exited session only once its layout is saved, a second or
  # so after the start: without one, the copy would not be listed at all.
  for _ in $(seq 100); do [ -s "$INFO/chatty-cactus/session-layout.kdl" ] && break; sleep 0.1; done
  check "its layout is saved" test -s "$INFO/chatty-cactus/session-layout.kdl"
  check "a pass through it succeeds" env ZELLIJ_REAPER_AUTO_RENAME=1 ZELLIJ_REAPER_ZELLIJ=/usr/local/bin/zellij-leftover $R run --quiet
  copy_to=$(sed -n 's/^\[[^]]*\]   -> renamed: chatty-cactus → //p' "$LOG" | tail -1)
  check "it renames the session" test -n "$copy_to"
  check "which runs on under its new name" sh -c "$Z list-sessions -n | grep -q '^$copy_to ' && ! $Z list-sessions -n | grep '^$copy_to ' | grep -q EXITED"
  check "its server is the same" running chatty-cactus
  check "the log tells of the copy zellij left" grep -q "] chatty-cactus \[EXITED\] :: copy zellij left when it renamed the session to $copy_to\$" "$LOG"
  check "and that the pass deleted it" grep -q '\]   -> deleted the copy: chatty-cactus$' "$LOG"
  check "zellij lists no copy" gone chatty-cactus
fi

echo "-- a coding agent's session follows the project it works in"
# A stand-in coding agent named as one: each line written to /tmp/agent-at
# starts a command in that directory once the one before has ended, as an
# agent runs its commands in the project it works on; "name:PATH" starts one
# in the folder of projects that names PATH, as a command working on files in
# full does; "stop" ends the last.
mkdir -p /srv/projects/web-app/.git /srv/projects/billing/.git
# The lines are the script's own, its $ signs for it to expand.
# shellcheck disable=SC2016
printf '%s\n' '#!/bin/sh' \
  'pid=' \
  'while :; do' \
  '  if [ -s /tmp/agent-at ]; then' \
  '    dir=$(cat /tmp/agent-at); : >/tmp/agent-at' \
  '    [ -n "$pid" ] && kill "$pid" 2>/dev/null; pid=' \
  '    case "$dir" in' \
  '      stop) ;;' \
  '      name:*) (cd /srv/projects && exec sh -c "sleep 100000; true" work "${dir#name:}") & pid=$! ;;' \
  '      *) (cd "$dir" && exec sleep 100000) & pid=$! ;;' \
  '    esac' \
  '    echo "${pid:-none}" >/tmp/agent-pid' \
  '  fi' \
  '  sleep 0.1' \
  'done' >/usr/local/sbin/codex
chmod +x /usr/local/sbin/codex
printf 'layout {\n    cwd "/srv/projects"\n    pane command="codex"\n}\n' >/tmp/agent.kdl
: >/tmp/agent-at
# work has the agent run a command in a directory, and waits until it runs: a
# pass that looks while the command is still on its way there counts nothing,
# and the four in a row that move a session are then three.
work() {
  local pid
  rm -f /tmp/agent-pid
  printf '%s\n' "$1" >/tmp/agent-at
  for _ in $(seq 200); do
    pid=$(cat /tmp/agent-pid 2>/dev/null)
    case "$pid:$1" in
      :*) ;;
      *:stop) return 0 ;;
      *:name:*) tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null | grep -qF " ${1#name:}" && return 0 ;;
      *) [ "$(cat "/proc/$pid/comm" 2>/dev/null)" = sleep ] && return 0 ;;
    esac
    sleep 0.1
  done
  echo "  (the agent did not start its command in $1)"
  return 1
}
# names runs a names pass, the one the names timer runs every few minutes.
names() { env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --names-only --quiet; }
start curious-crab /tmp/agent.kdl && wait_reachable curious-crab
for _ in $(seq 100); do grep -q 'title "codex"' "$INFO/$(file_of curious-crab)/session-metadata.kdl" 2>/dev/null && break; sleep 0.1; done
# A client attached, as a terminal left open on it.
script -qfec "$Z attach curious-crab" /dev/null >/dev/null 2>&1 &
client=$!
for _ in $(seq 100); do
  $Z --session curious-crab action list-clients 2>/dev/null | grep -q '^[0-9]' && break
  sleep 0.1
done
check "a names pass succeeds" names
first=$(sed -n 's/^\[[^]]*\]   -> renamed: curious-crab → //p' "$LOG" | tail -1)
check "it names the session after its folder and its agent" test "$first" = projects-codex
work /srv/projects/web-app
check "a pass with one command in web-app succeeds" names
check "one command is no project yet" listed "$first"
work name:/srv/projects/web-app/src
check "a pass with a second one, naming web-app from no repository, succeeds" names
check "the session is named after web-app" listed web-app
check "and the log says so" grep -q "]   -> renamed: $first → web-app\$" "$LOG"
work stop
check "a pass with the agent between commands succeeds" names
check "the name stays" listed web-app
for _ in 1 2 3; do work /srv/projects/billing; names; done
check "three commands in billing do not leave web-app" listed web-app
work /srv/projects/billing
check "a pass with a fourth one succeeds" names
check "the session follows it to billing" listed billing
# Back to web-app. zellij 0.44 and 0.45 refuse a session a name it had
# before, telling only the client attached, which writes it to zellij's log:
# the book of former names knows the session had web-app, so the pass asks
# for web-app-2 straight away. 0.43 and the main branch give the name back.
case "$ver" in
  0.44.* | 0.45.*) back=web-app-2 again=billing-2 third=web-app-3 ;;
  *) back=web-app again=billing third=web-app ;;
esac
# clean_names runs a names pass, and fails if it fails or a rename in it
# does: a names pass logs nothing unless a name changed, so its output says.
clean_names() {
  local out
  out=$(env ZELLIJ_REAPER_AUTO_RENAME=1 $R run --names-only 2>&1) || {
    echo "$out"
    return 1
  }
  ! grep 'could not rename' <<<"$out"
}
for i in 1 2 3 4; do
  work /srv/projects/web-app
  check "names pass $i back in web-app renames nothing in vain" clean_names
done
check "the session follows it back to web-app, as $back" listed "$back"
# A book from before 0.14.2 has no former names, and neither has one that was
# lost: the pass asks zellij for the name. With no client attached, 0.44 and
# 0.45 say it exists, though it is not listed; the pass learns that the
# session had it and asks for the tail.
rm -f ~/.local/state/zellij-reaper/former
kill "$client" 2>/dev/null
for _ in $(seq 100); do
  $Z --session "$back" action list-clients 2>/dev/null | grep -q '^[0-9]' || break
  sleep 0.1
done
for i in 1 2 3 4; do
  work /srv/projects/billing
  check "names pass $i back in billing, with no book and no client, renames nothing in vain" clean_names
done
check "the session follows it back to billing, as $again" listed "$again"
case "$ver" in
  0.44.* | 0.45.*) check "the book learned that the session had billing" grep -q '"billing"' ~/.local/state/zellij-reaper/former ;;
esac
# With a client attached again, zellij keeps the old name instead, telling
# only that client; the pass learns that too. The book knows web-app-2 from
# the passes since, so the tail is -3.
script -qfec "$Z attach $again" /dev/null >/dev/null 2>&1 &
client=$!
for _ in $(seq 100); do
  $Z --session "$again" action list-clients 2>/dev/null | grep -q '^[0-9]' && break
  sleep 0.1
done
for i in 1 2 3 4; do
  work /srv/projects/web-app
  check "names pass $i back in web-app, with a client, renames nothing in vain" clean_names
done
check "the session follows it back to web-app, as $third" listed "$third"
case "$ver" in
  0.44.* | 0.45.*) check "the book learned that the session had web-app" grep -q '"web-app"' ~/.local/state/zellij-reaper/former ;;
esac
# Work in no repository: a folder in the folder of projects the agent was
# started in is its project, and every folder in it, as output, stands for it.
mkdir -p /srv/projects/team-handbook/output /srv/projects/clients/acme/.git /srv/projects/clients/plans/2027
for i in 1 2 3 4; do
  work /srv/projects/team-handbook/output
  check "names pass $i in a folder in no repository renames nothing in vain" clean_names
done
check "the session follows it to the folder, by the folder's name" listed team-handbook
check "and the book keeps what the folder is called" grep -q '"name":"team-handbook"' ~/.local/state/zellij-reaper/projects
# A folder with a repository right in it holds projects, and is none.
for _ in 1 2 3 4; do
  work /srv/projects/clients
  names
done
check "a folder of projects does not take the session" listed team-handbook
# A plain folder in it is a project of its own.
for _ in 1 2 3 4; do
  work /srv/projects/clients/plans/2027
  names
done
check "a plain folder in a folder of projects takes it" listed plans
work stop
kill "$client" 2>/dev/null
for s in billing billing-2 web-app web-app-2 web-app-3 team-handbook plans; do
  $Z kill-session "$s" >/dev/null 2>&1
  $Z delete-session "$s" --force >/dev/null 2>&1
done

echo "-- a session zellij brought back follows its panes again"
# Someone starts a session under a name a pass once gave a session now gone:
# the name is theirs. zellij then loses the server, as at a restart, and
# brings the session back under the name it had; when a pass gave that name,
# the session is the passes' to rename again. zellij brings back only a
# session whose panes it saved, which it does for a command pane. 0.45 and
# later bring the panes back, titled as before; 0.43 and 0.44 bring a new
# shell, where the client starts it.
GIVEN=~/.local/state/zellij-reaper/named
mkdir -p /srv/handbook
printf 'layout {\n    pane name="Fix the login bug" command="sleep" {\n        args "100000"\n    }\n}\n' >/tmp/revive.kdl
# saved waits until zellij has saved a session's panes.
saved() {
  for _ in $(seq 300); do
    grep -q pane "$INFO/$(file_of "$1")/session-layout.kdl" 2>/dev/null && return 0
    sleep 0.1
  done
  return 1
}
pushd /srv/handbook >/dev/null || exit 1
start write-the-docs /tmp/revive.kdl
popd >/dev/null || exit 1
printf 'write-the-docs\n' >>"$GIVEN"
# Until zellij has saved the panes, nothing tells a session made anew from
# one brought back.
check "zellij saves the new session's panes" saved write-the-docs
check "a names pass succeeds" names
check "a session made anew keeps the name it was started under" listed write-the-docs
check "and the name is no longer a given one" sh -c "! grep -qxF write-the-docs $GIVEN"
# The same session as if a pass had named it, brought back from exited.
printf 'write-the-docs\n' >>"$GIVEN"
kill -9 "$(server_pid write-the-docs)"
wait_exited write-the-docs
pushd /srv/handbook >/dev/null || exit 1
timeout 20 $Z attach --create-background write-the-docs >/dev/null 2>&1
popd >/dev/null || exit 1
wait_reachable write-the-docs
# The server it started writes the session's files anew every second.
sleep 2
check "a names pass succeeds" names
check "the session zellij brought back is named after what it shows" listed_any fix-the-login-bug handbook
check "and the log says so" grep -qE "]   -> renamed: write-the-docs → (fix-the-login-bug|handbook)\$" "$LOG"
for s in fix-the-login-bug handbook write-the-docs; do
  $Z kill-session "$s" >/dev/null 2>&1
  $Z delete-session "$s" --force >/dev/null 2>&1
done

echo "-- a session made anew while a pass runs"
# The zellij here stands in for someone at another terminal: once the pass has
# deleted the first of two sessions due, the other one is deleted and made
# again under its name, with a job in it.
# shellcheck disable=SC2016 # expanded in the wrapper, not here
printf '%s\n' '#!/bin/bash' \
  'zellij "$@" || exit' \
  'case "$1 $2" in' \
  '  "delete-session due-one") other=due-two ;;' \
  '  "delete-session due-two") other=due-one ;;' \
  '  *) exit 0 ;;' \
  'esac' \
  '[ -e /tmp/made-anew ] && exit 0' \
  'echo "$other" >/tmp/made-anew' \
  '{ zellij delete-session "$other" --force' \
  '  timeout 20 zellij attach --create-background "$other"' \
  '  sleep 1' \
  '  zellij --session "$other" run -- sleep 88888' \
  '  for _ in $(seq 50); do pgrep -f "^sleep 88888" && break; sleep 0.1; done' \
  '} </dev/null >/dev/null 2>&1' \
  'exit 0' >/usr/local/bin/zellij-anew
chmod +x /usr/local/bin/zellij-anew
start due-one && age_ptys due-one '-3 hours'
start due-two && age_ptys due-two '-3 hours'
check "both sessions are due" is_code due-one idle-old
check "both sessions are due" is_code due-two idle-old
check "a pass succeeds" env ZELLIJ_REAPER_ZELLIJ=/usr/local/bin/zellij-anew $R run --quiet
anew=$(cat /tmp/made-anew 2>/dev/null)
check "one was made anew meanwhile" test -n "$anew"
check "the pass keeps it" still_listed "$anew"
check "and its job runs on" pgrep -f '^sleep 88888'
check "the log says why" grep -qE "]   -> kept: $anew :: (running in a pane|its (server|socket|name)) .*since the check" "$LOG"
$Z delete-session "$anew" --force >/dev/null 2>&1

echo "-- a session whose commands have all ended"
# zellij keeps an ended command's pane, with no process, until a key is pressed
# in it: nothing runs in the session, and nothing will. Two passes a wait apart
# tell it from one that is starting; here the book of quiet sessions is told the
# first was hours ago. The files of the session are as the first pass left them:
# zellij writes them anew when a pass asks it for the sessions, which is no use
# of the session.
printf 'layout {\n  pane command="true"\n}\n' >/tmp/ended.kdl
timeout 20 $Z --layout /tmp/ended.kdl attach --create-background all-ended >/dev/null 2>&1
wait_reachable all-ended
for _ in $(seq 100); do
  ended=$(server_pid all-ended)
  [ -n "$ended" ] && [ -z "$(pgrep -P "$ended")" ] && [ -f "$INFO/$(file_of all-ended)/session-metadata.kdl" ] && break
  sleep 0.1
done
sleep 2
check "it is not due at first" is_code all-ended no-panes
# hours_ago makes the book's first quiet pass one of five hours ago.
QUIET="$HOME/.local/state/zellij-reaper/quiet"
hours_ago() { awk -F '\t' -v OFS='\t' '$1 == "all-ended" { $3 -= 18000 } { print }' "$QUIET" >/tmp/quiet && cp /tmp/quiet "$QUIET"; }
check "a pass succeeds" $R run --quiet
check "it keeps the session, and notes when it saw it" grep -q '^all-ended	' "$QUIET"
# Someone lists the sessions a while after: that counts as a use.
hours_ago
sleep 7
$Z list-sessions >/dev/null 2>&1
sleep 2
check "a pass succeeds" $R run --quiet
check "a use since then keeps it" still_listed all-ended
check "and the wait starts over there" sh -c "[ \$((\$(date +%s) - \$(sed -n 's/^all-ended	[0-9]*	//p' '$QUIET'))) -lt 60 ]"
check "a pass succeeds" $R run --quiet
hours_ago
# Past what a pass's own questions may still cause.
sleep 7
check "a pass succeeds" $R run --quiet
# 0.43 writes a session's files every second, so when it was last used cannot
# be told: it stays.
case "$($Z --version)" in
  *' 0.43.'*) check "this zellij cannot tell, and it stays" still_listed all-ended ;;
  *) check "past the wait it is deleted" gone all-ended ;;
esac
$Z delete-session all-ended --force >/dev/null 2>&1
# The same with a job the command left behind: it is under process 1 by now,
# no child of the server's, and still has the pane's terminal open.
# The command ends once the job is on its own (sleep runs only after setsid).
# shellcheck disable=SC2016 # expanded in the pane, not here
printf '%s\n' 'setsid sleep 66666 &' 'until pgrep -xf "sleep 66666" >/dev/null; do sleep 0.1; done' 'sleep 1' >/tmp/left.sh
printf 'layout {\n  pane command="bash" {\n    args "/tmp/left.sh"\n  }\n}\n' >/tmp/left.kdl
timeout 20 $Z --layout /tmp/left.kdl attach --create-background all-ended >/dev/null 2>&1
wait_reachable all-ended
for _ in $(seq 100); do
  ended=$(server_pid all-ended)
  [ -n "$ended" ] && [ -z "$(pgrep -P "$ended")" ] && pgrep -f '^sleep 66666' >/dev/null && break
  sleep 0.1
done
sleep 2
check "a pass succeeds" $R run --quiet
hours_ago
sleep 7
check "a pass succeeds" $R run --quiet
check "a job left behind keeps the session" still_listed all-ended
check "and runs on" pgrep -f '^sleep 66666'
$Z delete-session all-ended --force >/dev/null 2>&1
# And with a shell at its prompt beside it, unused for hours: what the job
# prints is a use of the session, though no process of a pane has its terminal.
printf '%s\n' 'while :; do echo tick; : >/tmp/ticking; sleep 1; done' >/tmp/tick.sh
printf '%s\n' 'setsid bash /tmp/tick.sh &' 'until [ -e /tmp/ticking ]; do sleep 0.1; done' 'sleep 1' >/tmp/beside.sh
printf 'layout {\n  pane\n  pane command="bash" {\n    args "/tmp/beside.sh"\n  }\n}\n' >/tmp/beside.kdl
start beside /tmp/beside.kdl
# Until the pane's command has ended and only the shell is left.
for _ in $(seq 100); do [ -e /tmp/ticking ] && ! pgrep -xf 'bash /tmp/beside.sh' >/dev/null && break; sleep 0.1; done
age_ptys beside '-3 hours'
sleep 2
check "a job that prints beside an idle shell is a use" is_code beside idle-recent
$Z delete-session beside --force >/dev/null 2>&1

echo "-- only the session zellij lists is judged"
# A server started with another socket directory, as an older zellij's has, or
# one started without XDG_RUNTIME_DIR, can have a session of the same name. It
# is the oldest server here, as one from before an upgrade is, and has been idle
# for hours; the one zellij lists, which a delete by name would end, runs a job.
# So the sessions of the scenarios before go first. A zellij that keeps its
# sessions by id has one index for both.
if by_id; then
  echo "  (not on a zellij that keeps its sessions by id)"
else
  for p in $(pgrep -f -- '--server /'); do kill -9 "$p"; done
  sleep 1
  $Z delete-all-sessions --yes --force >/dev/null 2>&1
  ZELLIJ_SOCKET_DIR=/tmp/other timeout 20 $Z attach --create-background twin >/dev/null 2>&1
  other=$(pgrep -f -- "--server /tmp/other/.*/twin\$" | head -1)
  check "a session of another socket directory runs" test -n "$other"
  timeout 20 $Z attach --create-background twin >/dev/null 2>&1
  wait_reachable twin
  twin=$(pgrep -f -- "--server .*/twin\$" | grep -vx "$other" | head -1)
  check "and one of its name where zellij lists from" test -n "$twin"
  $Z --session twin run -- sleep 77777 >/dev/null 2>&1
  for _ in $(seq 100); do pgrep -f '^sleep 77777' >/dev/null && break; sleep 0.1; done
  for c in $(pgrep -P "$other") $(pgrep -P "$twin"); do
    t=$(readlink "/proc/$c/fd/0") && case "$t" in /dev/pts/*) touch -d '-5 hours' "$t" ;; esac
  done
  # zellij leaves a session out of its list while its server is slow to answer.
  for _ in 1 2 3 4 5; do [ "$(code twin)" != absent ] && break; sleep 1; done
  check "the listed one is judged by its own panes" is_code twin busy
  check "a pass succeeds" $R run --quiet
  check "and leaves its job running" pgrep -f '^sleep 77777'
  kill -9 "$other" "$twin"
  sleep 1
  $Z delete-session twin --force >/dev/null 2>&1
fi

if by_id; then
  echo "-- an index that cannot be read"
  # zellij keeps sessions by id and the names in its index. One that cannot be
  # read, from a newer zellij say, leaves zellij listing ids, which no
  # protection names: every session is kept, and recover repairs nothing,
  # since no broken name can be told from a live one. This comes last: the
  # index does not come back whole.
  start idx-idle && age_ptys idx-idle '-3 hours'
  # The session's files are written a moment after it starts.
  for _ in $(seq 100); do
    [ -f "$INFO/$(file_of idx-idle)/session-metadata.kdl" ] && break
    sleep 0.1
  done
  check "the idle session is due" is_code idx-idle idle-old
  # The servers keep the index they have open, under its new name; zellij's
  # commands and the reaper find one that cannot be read in its place.
  mv "$INDEX" "$INDEX.kept"
  printf 'not a database' >"$INDEX"
  check "every session reads as name unknown" sh -c "$R plan --json | jq -e '(.sessions | length) > 0 and all(.sessions[]; .code == \"name-unknown\")' >/dev/null"
  check "a pass succeeds" $R run --quiet
  check "and keeps every session" running idx-idle
  check "it says why in the log" grep -q 'so every session is kept$' "$LOG"
  check "recover changes nothing, and says so with its status" sh -c "! $R recover --aggressive >/tmp/recover.out 2>&1 && grep -q 'cannot be read' /tmp/recover.out"
  check "the session is still there" running idx-idle
fi

echo "passed $pass, failed $fail"
[ "$fail" = 0 ]
