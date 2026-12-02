#!/usr/bin/env bash
# Paperboat device smoke suite.
#
# Runs the user-visible baseline on the real test machines after every build:
# doctor and version on every device, then from the Linux client against each
# launch target (Linux and macOS): short exec, long exec, terminal input, managed
# SSH (short and held), 50 MiB transfer with hash check; all-pairs interactive
# terminals (resize, controls, paste, Unicode, Vim/less/htop) with exact cleanup; previews on the Unix
# devices. Optional `--update <dir>` adds the update-continuity check.
#
# Usage:
#   tools/device-smoke/smoke.sh --expect-version <version> [options]
# Options:
#   --expect-version V   version every device must report (required)
#   --windows-install-json FILE  saved Windows pb install --json output (required for Windows)
#   --targets LIST       comma list of launch targets (default: configured Linux and macOS targets)
#   --long-seconds N     duration of long exec (default 420)
#   --ssh-seconds N      duration of held SSH (default 200)
#   --skip LIST          comma list of test ids to skip (e.g. preview,transfer)
#   --only-check ID      run one exact feature check, plus version/doctor baselines
#   --only-list FILE     run exactly the check ids listed in FILE (one per line), plus baselines
#   --update DIR         after the baseline, update each target with the build in DIR
#                        (pb-linux-amd64, pb-darwin-arm64, pb-windows-amd64.exe)
#                        while a terminal and a long exec are running, then verify
#                        they recover and the version changed.
#   --update-version V   version the --update build reports (required with --update)
#   --teammate DEVICE    the independent teammate's device for inbox-approval and team checks (default: configured teammate; a SMOKE_CT_MAP name works)
#
# Output: a PASS/FAIL table and .build-free JSON at
#   tools/device-smoke/results/<UTC timestamp>.json
# Exit status is non-zero when any test fails.
#
# Configure targets in ~/.config/paperboat-dev/targets.json (see targets.example.json).
# Set PB_DEV_TARGETS_FILE to use another file.

if [ "${PAPERBOAT_SMOKE_SNAPSHOT:-}" != 1 ]; then
  exec python3 "$(dirname "$0")/snapshot_run.py" "$0" "$@"
fi
set -uo pipefail

HERE=$PAPERBOAT_SMOKE_SOURCE_DIR
. "$HERE/ct_env.sh"
# Team creation needs a paid Checkout: team checks reuse this retained paid team.
SMOKE_TEAM=${PAPERBOAT_SMOKE_TEAM:-paperboat-smoke-paid}
RESULTS_DIR=${SMOKE_RESULTS_DIR:-"$HERE/results"}
STAMP=$(date -u +%Y%m%dT%H%M%SZ)
RUN_ID="smoke$(date -u +%H%M%S)$RANDOM"

EXPECT_VERSION=""
LINUX_TARGET=${SMOKE_LINUX_NAME:-linux}
MACOS_TARGET=${SMOKE_MACOS_NAME:-macos}
WINDOWS_TARGET=${SMOKE_WINDOWS_NAME:-windows}
PEER_TARGET=${SMOKE_PEER_NAME:-linux-peer}
MEMBER_TARGET=${SMOKE_TEAMMATE_NAME:-teammate}
TARGETS="$LINUX_TARGET,$MACOS_TARGET"
# CLIENT is the Linux device that drives every pair; PEER is the second Linux device. SMOKE_CT_MAP
# (name=host:container,...) stands a disposable systemd container on a Docker host in for a device name;
# SMOKE_CT_USER / SMOKE_CT_UID / SMOKE_CT_DOCKER set the container user (pbt/1000) and docker command ("sudo docker").
CLIENT=${SMOKE_CLIENT:-$LINUX_TARGET}
PEER=${SMOKE_PEER:-$PEER_TARGET}
LONG_EXEC=420
LONG_SSH=200
SKIP=""
ONLY_CHECK=""
ONLY_LIST=""
UPDATE_DIR=""
UPDATE_VERSION=""
WINDOWS_INSTALL_JSON=""
TEAMMATE=$MEMBER_TARGET

while [ $# -gt 0 ]; do
  case "$1" in
    --expect-version) EXPECT_VERSION=$2; shift 2 ;;
    --windows-install-json) WINDOWS_INSTALL_JSON=$2; shift 2 ;;
    --targets) TARGETS=$2; shift 2 ;;
    --long-seconds) LONG_EXEC=$2; shift 2 ;;
    --ssh-seconds) LONG_SSH=$2; shift 2 ;;
    --skip) SKIP=$2; shift 2 ;;
    --only-check) ONLY_CHECK=$2; shift 2 ;;
    --only-list) ONLY_LIST=$2; shift 2 ;;
    --update) UPDATE_DIR=$2; shift 2 ;;
    --update-version) UPDATE_VERSION=$2; shift 2 ;;
    --teammate) TEAMMATE=$2; shift 2 ;;
    -h|--help) sed -n '2,33p' "$0"; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done
for duration in "$LONG_EXEC" "$LONG_SSH"; do
  if ! [[ "$duration" =~ ^[0-9]+$ ]] || [ "$duration" -lt 1 ] || [ "$duration" -gt 86400 ]; then
    echo "long-check durations must be 1..86400 seconds" >&2
    exit 2
  fi
done
[ -n "$EXPECT_VERSION" ] || { echo "--expect-version is required" >&2; exit 2; }
ONLY_IDS="|" ONLY_GROUPS="|"
if [ -n "$ONLY_LIST" ]; then
  [ -r "$ONLY_LIST" ] || { echo "--only-list file is not readable: $ONLY_LIST" >&2; exit 2; }
  while IFS= read -r listed; do
    case "$listed" in ''|'#'*) continue ;; esac
    ONLY_IDS+="$listed|"; ONLY_GROUPS+="${listed%%:*}|"
  done < "$ONLY_LIST"
fi
[ -z "$UPDATE_DIR" ] || [ -n "$UPDATE_VERSION" ] || { echo "--update requires --update-version" >&2; exit 2; }
[ -n "${SMOKE_MACOS_PASSWORD:-}" ] || [[ ",$TARGETS," != *,"${MACOS_TARGET}",* ]] || { echo "export SMOKE_MACOS_PASSWORD (see the local development target configuration)" >&2; exit 2; }
[ -n "${SMOKE_LINUX_PEER_PASSWORD:-}" ] || [ -n "${SMOKE_CT_MAP:-}" ] || [[ ",$TARGETS," != *,"${PEER_TARGET}",* ]] || { echo "export SMOKE_LINUX_PEER_PASSWORD (see the local development target configuration)" >&2; exit 2; }
[ -n "${SMOKE_WINDOWS_PASSWORD:-}" ] || [[ ",$TARGETS," != *,"${WINDOWS_TARGET}",* ]] || { echo "export SMOKE_WINDOWS_PASSWORD (see the local development target configuration)" >&2; exit 2; }
command -v sshpass >/dev/null || { echo "sshpass is required" >&2; exit 2; }
mkdir -p "$RESULTS_DIR"
# Preflight: a Docker host whose logind stopped retiring sessions warns above 50, fails above 500.
if [ -n "${SMOKE_CT_MAP:-}" ]; then
  python3 "$HERE/host_sessions.py" $(for pair in ${SMOKE_CT_MAP//,/ }; do value=${pair#*=}; echo "${value%%:*}"; done | sort -u) || exit 2
fi

# ---------------------------------------------------------------- devices
PB_LINUX='$HOME/.local/bin/pb'
PB_MACOS=${SMOKE_MACOS_PB:-/Library/PrivilegedHelperTools/Paperboat/users/u501/bin/pb}
# The macOS target is the configured Mac, or with SMOKE_APPLE_JUMP_PASSFILE the Tart VM behind it (SMOKE_MACOS_PASSWORD is then the
# VM user's password, the file holds the Mac's; SMOKE_APPLE_PB is the pb path in the VM).
MACOS_LOGIN=${SMOKE_MACOS_SSH:-}; MACOS_OPTS=()
if [ -n "${SMOKE_APPLE_JUMP_PASSFILE:-}" ]; then
  MACOS_LOGIN=${SMOKE_MACOS_VM_SSH:?set the macOS VM SSH login}; PB_MACOS=${SMOKE_APPLE_PB:?set SMOKE_APPLE_PB to the pb path in the VM}
  MACOS_OPTS=(-o "ProxyCommand=sshpass -f $SMOKE_APPLE_JUMP_PASSFILE ssh -o StrictHostKeyChecking=accept-new -W %h:%p ${SMOKE_MACOS_SSH:?set the macOS SSH login}")
fi
PB_WINDOWS=""
if [[ ",$TARGETS," == *,"${WINDOWS_TARGET}",* ]]; then
  PB_WINDOWS=$(python3 "$HERE/install_path.py" "$WINDOWS_INSTALL_JSON") || exit 2
fi
SSH_OPTS=(-o ConnectTimeout=15 -o ServerAliveInterval=30 -o StrictHostKeyChecking=accept-new)

ct_of() { # ct_of DEVICE: host:container for a device that is a container, else nothing
  local pair map=${SMOKE_CT_MAP:-}
  for pair in ${map//,/ }; do [ "${pair%%=*}" = "$1" ] && { echo "${pair#*=}"; return 0; }; done
  return 1
}
same_ct_host() { # same_ct_host A B: both devices are containers on one Docker host
  local a b
  a=$(ct_of "$1") && b=$(ct_of "$2") && [ "${a%%:*}" = "${b%%:*}" ]
}
container_on() { # container_on HOST:CONTAINER CMD... : run as the enrolled user inside the container
  local host=${1%%:*} ct=${1#*:}; shift
  ssh "${SSH_OPTS[@]}" -o BatchMode=yes "$host" "$CT_DOCKER exec -i -u $CT_USER -e HOME=$CT_HOME -e XDG_RUNTIME_DIR=$CT_RUNDIR $ct bash -lc $(printf '%q' "$*")"
}

# on DEVICE CMD... : run a POSIX shell or PowerShell command and print its output.
on() {
  local at seconds=$SECONDS rc=0
  at=$(date +%FT%T%z)
  on_device "$@" || rc=$?
  trace_command "$at" $((SECONDS - seconds)) "$rc" "$@"
  return "$rc"
}

# The private command trace beside the log: when, seconds, exit code, device, command. Never stdin or output.
trace_command() {
  local line="$1 ${2}s rc=$3 $4: ${*:5}" secret
  for secret in "${SMOKE_MACOS_PASSWORD:-}" "${SMOKE_WINDOWS_PASSWORD:-}" "${SMOKE_LINUX_PEER_PASSWORD:-}"; do
    [ -z "$secret" ] || line=${line//"$secret"/***}
  done
  (umask 077; mkdir -p "$RESULTS_DIR/diagnostics" && printf '%s\n' "$line" >>"$RESULTS_DIR/diagnostics/$RUN_ID.commands") 2>/dev/null || true
}

on_device() {
  local device=$1 where; shift
  if where=$(ct_of "$device"); then container_on "$where" "$*"; return; fi
  case "$device" in
    "${LINUX_TARGET}") ssh "${SSH_OPTS[@]}" -o BatchMode=yes "${SMOKE_LINUX_SSH:?set the Linux SSH login}" "$*" ;;
    "${MEMBER_TARGET}") ssh "${SSH_OPTS[@]}" -o BatchMode=yes "${SMOKE_MEMBER_SSH:?set the teammate SSH login}" "$*" ;;
    "${PEER_TARGET}") SSHPASS="$SMOKE_LINUX_PEER_PASSWORD" sshpass -e ssh "${SSH_OPTS[@]}" "${SMOKE_LINUX_PEER_SSH:?set the Linux peer SSH login}" "$*" ;;
    "${MACOS_TARGET}") SSHPASS="$SMOKE_MACOS_PASSWORD" sshpass -e ssh "${SSH_OPTS[@]}" "${MACOS_OPTS[@]}" "${MACOS_LOGIN:?set the macOS SSH login}" \
      "security unlock-keychain -p '$SMOKE_MACOS_PASSWORD' ~/Library/Keychains/login.keychain-db >/dev/null 2>&1; export PATH=/opt/homebrew/opt/python@3.12/libexec/bin:/opt/homebrew/bin:\$PATH; $*" ;;
    "${WINDOWS_TARGET}") local encoded
      encoded=$(printf '%s' "$*" | iconv -t UTF-16LE | base64 -w0)
      SSHPASS="$SMOKE_WINDOWS_PASSWORD" sshpass -e ssh "${SSH_OPTS[@]}" "${SMOKE_WINDOWS_SSH:?set the Windows SSH login}" "powershell -NoProfile -NonInteractive -EncodedCommand $encoded" ;;
    *) echo "unknown device $device" >&2; return 2 ;;
  esac
}

pb_on() { # pb_on DEVICE ARGS... (args are already quoted for the remote shell)
  local device=$1; shift
  ct_of "$device" >/dev/null && { on "$device" "$PB_LINUX $*"; return; }
  case "$device" in
    "${LINUX_TARGET}") on "$LINUX_TARGET" "$PB_LINUX $*" ;;
    "${PEER_TARGET}") on "$PEER_TARGET" "$PB_LINUX $*" ;;
    "${MACOS_TARGET}") on "$MACOS_TARGET" "$PB_MACOS $*" ;;
    "${WINDOWS_TARGET}") on "$WINDOWS_TARGET" "& '${PB_WINDOWS//\'/\'\'}' $*" ;;
  esac
}

# ctl DEVICE CMD...: the shell for a device's check scripts and their job and gate files. On the device; for the Windows
# device (its checks run here against pb.exe, winhost.py) a local bash with PB_SMOKE_WINDOWS_PB set. Scripts are staged in
# /tmp/$RUN_ID either way, so the same command strings work for both.
ctl() {
  local device=$1; shift
  if [ "$device" = "$WINDOWS_TARGET" ]; then
    PB_SMOKE_WINDOWS_PB="$PB_WINDOWS" PAPERBOAT_SMOKE_TEAM="$SMOKE_TEAM" bash -c "$*"
  else
    on "$device" "$*"
  fi
}

# device_py DEVICE SCRIPT ARGS...: run one staged check script where its device is.
device_py() {
  local device=$1 script=$2; shift 2
  # A Windows target needs its pb.exe path for steps that run `pb` there (windows_target.target_pb): only then is it set,
  # so every other command string stays exactly as it was.
  local target_pb=""
  [ -z "$PB_WINDOWS" ] || [[ " $* " != *" $WINDOWS_TARGET "* ]] || target_pb="PB_SMOKE_TARGET_WINDOWS_PB=$(printf %q "$PB_WINDOWS") "
  # On a Unix target the script runs on the device itself, so that home is the one under test.
  local own_home=""
  [ "$device" = "$WINDOWS_TARGET" ] || own_home="PB_SMOKE_ALLOW_REAL_HOME=1 "
  # The paid-host settings of the public TCP step reach the device only when the operator set them (SMOKE_PAID_TCP_HOST=env
  # means the device itself is the paid host).
  local paid=""
  [ -z "${SMOKE_PAID_TCP_HOST:-}" ] || paid+="SMOKE_PAID_TCP_HOST=$(printf %q "$SMOKE_PAID_TCP_HOST") "
  [ -z "${SMOKE_PAID_TCP_PB:-}" ] || paid+="SMOKE_PAID_TCP_PB=$(printf %q "$SMOKE_PAID_TCP_PB") "
  ctl "$device" "${paid}${target_pb}${own_home}PAPERBOAT_SMOKE_TEAM=$(printf %q "$SMOKE_TEAM") python3 /tmp/$RUN_ID/$script $*"
}

# ---------------------------------------------------------------- results
declare -a ROWS=()
FAILED=0
BLOCKED_ROWS="|"  # rows the sign-in preflight already failed: their checks do not run
declare -A SIGN_INS=()
record() { # record ID STATUS SECONDS DETAIL
  local id=$1 status=$2 secs=$3 detail=${4:-} failure_code=${5:-}
  ROWS+=("$id|$status|$secs|${detail//|//}|$failure_code")
  # NOT RUN: a row that needs something this run does not have (its own line in the summary, never PASS, never SKIP)
  [ "$status" = PASS ] || [ "$status" = SKIP ] || [ "$status" = "NOT RUN" ] || FAILED=1
  printf '%-28s %-5s %6ss  %s\n' "$id" "$status" "$secs" "${detail:0:150}"
  # copy the devices' logs before the next check changes them
  [ "$status" != FAIL ] || [ -z "${SMOKE_ON_FAIL:-}" ] || timeout 900 "$SMOKE_ON_FAIL" fail "$id" </dev/null >"$(diag_file "onfail-$id")" 2>&1 || true
}
# diag_file NAME: a private file in results/diagnostics for one check's full output (kept, never printed or shared)
diag_file() {
  (umask 077; mkdir -p "$RESULTS_DIR/diagnostics" && chmod 0700 "$RESULTS_DIR/diagnostics") && echo "$RESULTS_DIR/diagnostics/$RUN_ID.$1.log"
}
# Preserve the actual failure without exposing command output in shared receipts.
record_command_failure() {
  local id=$1 seconds=$2 output=$3 diagnostic code detail
  mkdir -p "$RESULTS_DIR/diagnostics"
  chmod 0700 "$RESULTS_DIR/diagnostics"
  diagnostic=$(umask 077; mktemp "$RESULTS_DIR/diagnostics/$RUN_ID.XXXXXX") || return 1
  printf '%s' "$output" > "$diagnostic"
  code=$(python3 "$HERE/failure_triage.py" "$diagnostic")
  detail="command failed; private diagnostics: $diagnostic"
  [ "$code" != network_dns ] || detail="NETWORK network_dns; $detail"
  record "$id" FAIL "$seconds" "$detail" "$code"
}

skipped() {
  [[ "$BLOCKED_ROWS" != *"|$1|"* ]] || return 0
  if [ -n "$ONLY_LIST" ] && [[ "$ONLY_IDS" != *"|$1|"* && "$ONLY_GROUPS" != *"|$1|"* ]]; then
    return 0
  fi
  if [ -n "$ONLY_CHECK" ] && [ "$1" != "$ONLY_CHECK" ] && [ "$1" != "${ONLY_CHECK%%:*}" ]; then
    return 0
  fi
  [[ ",$SKIP," == *",$1,"* ]]
}
now() { date +%s; }
# Only the final receipt belongs to the remote wrapper; command stdout may
# contain a misleading rc=0. The SSH transport must also have succeeded.
command_ok() {
  [ "$1" = 0 ] && [ "$(tr -d '\r' <<<"$2" | tail -n 1)" = rc=0 ]
}
marker_present() { grep -Fxq -- "$2" <<<"$(tr -d '\r' <<<"$1")"; }
# The version as a whole word of stdin ("1.2" is not in "1.2.3", "dev-abc" is not a prefix of "dev-abcdef").
has_version() { grep -qE "(^|[^[:alnum:]._-])${1//./\\.}([^[:alnum:]._-]|\$)"; }

# ---------------------------------------------------------------- tests
check_device() { # doctor + version on the device itself
  local d=$1 t0 out
  t0=$(now); out=$(pb_on "$d" --version 2>&1)
  if has_version "$EXPECT_VERSION" <<<"$out"; then record "version:$d" PASS $(( $(now)-t0 ))
  else record_command_failure "version:$d" $(( $(now)-t0 )) "$out"; fi
  t0=$(now); out=$(pb_on "$d" doctor 2>&1)
  if grep -q "Paperboat is healthy" <<<"$out"; then record "doctor:$d" PASS $(( $(now)-t0 ))
  else record_command_failure "doctor:$d" $(( $(now)-t0 )) "$out"; fi
  [ "$d" != "$WINDOWS_TARGET" ] && ! skipped inventory && check_inventory "$d"
  return 0
}

# inventory:DEVICE: after the install, nothing of another version remains on the device (no old process, unit,
# socket, pin, release slot or generation file). The privileged `inventory --check` only reports.
check_inventory() {
  local d=$1 t0 out status pass="" stdin_flag=""
  case "$d" in "${MACOS_TARGET}") pass=$SMOKE_MACOS_PASSWORD ;; "${PEER_TARGET}") pass=${SMOKE_LINUX_PEER_PASSWORD:-} ;; esac
  [ -z "$pass" ] || stdin_flag=1
  t0=$(now)
  on "$d" "mkdir -p /tmp/$RUN_ID && cat > /tmp/$RUN_ID/install_inventory_check.sh" < "$HERE/install_inventory_check.sh" >/dev/null
  out=$(printf '%s\n' "$pass" | on "$d" "PB_SUDO_STDIN=$stdin_flag sh /tmp/$RUN_ID/install_inventory_check.sh; echo rc=\$?" 2>&1); status=$?
  if command_ok "$status" "$out" && grep -q '"ok":true' <<<"$out"; then record "inventory:$d" PASS $(( $(now)-t0 ))
  else record_command_failure "inventory:$d" $(( $(now)-t0 )) "$out"; fi
}

remote_echo_cmd() { # command that prints $2 on target $1
  if [ "$1" = "$WINDOWS_TARGET" ]; then echo "cmd /c echo $2"; else echo "echo $2"; fi
}

test_exec() { # test_exec TARGET [ID-PREFIX]
  local t=$1 prefix=${2:-exec} marker="ex-$RUN_ID" t0 out status
  t0=$(now); out=$(on "$CLIENT" "timeout 120 $PB_LINUX exec $t -- $(remote_echo_cmd "$t" "$marker"); echo rc=\$?" 2>&1); status=$?
  if command_ok "$status" "$out" && marker_present "$out" "$marker"; then record "$prefix:$t" PASS $(( $(now)-t0 ))
  else record_command_failure "$prefix:$t" $(( $(now)-t0 )) "$out"; fi
}

# Long work runs on Linux test machine in the background as uploaded job scripts, so remote
# commands never need nested shell quoting. Results are collected later.
device_job() { # device_job DEVICE TAG (job body on stdin)
  local device=$1 tag=$2
  ctl "$device" "mkdir -p /tmp/$RUN_ID && cat > /tmp/$RUN_ID/$tag.sh" >/dev/null
  ctl "$device" "cd /tmp/$RUN_ID && (nohup sh -c 'date +%s > $tag.start; sh $tag.sh > $tag.out 2>&1; echo rc=\$? >> $tag.out; date +%s > $tag.end' >/dev/null 2>&1 &)" >/dev/null
}
start_long_exec() { # start_long_exec TARGET TAG SECONDS
  local t=$1 tag=$2 secs=$3
  if [ "$t" = "$WINDOWS_TARGET" ]; then
    printf '%s\n' "timeout $((secs+300)) $PB_LINUX exec $t -- powershell -NoProfile -Command \"Start-Sleep $secs; 'FINAL'\"" | device_job "$CLIENT" "$tag"
  else
    printf '%s\n' "timeout $((secs+300)) $PB_LINUX exec $t -- sh -c 'sleep $secs; echo FINAL'" | device_job "$CLIENT" "$tag"
  fi
}
start_long_ssh() {
  local t=$1 tag=$2 secs=$3
  if [ "$t" = "$WINDOWS_TARGET" ]; then
    printf '%s\n' "timeout $((secs+300)) $PB_LINUX ssh $t -- powershell -NoProfile -Command \"Start-Sleep $secs; 'SSHFINAL'\" < /dev/null" | device_job "$CLIENT" "$tag"
  else
    printf '%s\n' "timeout $((secs+300)) $PB_LINUX ssh $t -- \"sleep $secs; echo SSHFINAL\" < /dev/null" | device_job "$CLIENT" "$tag"
  fi
}
collect() { # collect ID TAG EXPECT-MARKER : waits for the background job
  local id=$1 tag=$2 want=$3 minimum=${4:-0} out status completed=0 deadline
  deadline=$(( $(now)+minimum+300 ))
  while [ "$(now)" -lt "$deadline" ]; do
    if on "$CLIENT" "test -f /tmp/$RUN_ID/$tag.end"; then completed=1; break; fi
    sleep 15
  done
  [ "$completed" = 1 ] || { record_command_failure "$id" "$((minimum+300))" "job did not finish before deadline: $(on "$CLIENT" "cat /tmp/$RUN_ID/$tag.out" 2>&1)"; return; }
  out=$(on "$CLIENT" "cat /tmp/$RUN_ID/$tag.out; echo; echo dur=\$(( \$(cat /tmp/$RUN_ID/$tag.end 2>/dev/null || date +%s) - \$(cat /tmp/$RUN_ID/$tag.start) ))" 2>&1)
  status=$?
  local dur; dur=$(grep -oE 'dur=[0-9]+' <<<"$out" | cut -d= -f2)
  if [ "$status" = 0 ] && marker_present "$out" "$want" && [ "$(grep -v '^dur=' <<<"$out" | sed '/^$/d' | tail -1)" = rc=0 ] && [[ "$dur" =~ ^[0-9]+$ ]] \
      && [ "$dur" -ge "$minimum" ]; then record "$id" PASS "${dur:-?}"
  else record_command_failure "$id" "${dur:-?}" "$out"; fi
}

# The command runs in the target's login shell (cmd.exe on Windows): a nested `cmd /c echo` prints the marker with a stray quote.
test_ssh_short() {
  local t=$1 marker="ssh-$RUN_ID" t0 out status
  t0=$(now); out=$(on "$CLIENT" "timeout 120 $PB_LINUX ssh $t -- echo $marker < /dev/null; echo rc=\$?" 2>&1); status=$?
  if command_ok "$status" "$out" && marker_present "$out" "$marker"; then record "ssh:$t" PASS $(( $(now)-t0 ))
  else record_command_failure "ssh:$t" $(( $(now)-t0 )) "$out"; fi
}

# Terminal: a real PTY session from Linux test machine. The driver is uploaded once; it sends
# an input line that computes 6*7 and waits for the computed answer.
TERM_DRIVER=$(cat <<'PY'
import os, pty, sys, time, select, signal
pb, target, name, line, token = sys.argv[1:6]
pid, fd = pty.fork()
if pid == 0:
    os.execv(pb, [pb, "connect", target, "--name", name, "--status-bar", "off"])
buf = b""
def read_until(tok, deadline):
    global buf
    while time.time() < deadline:
        r, _, _ = select.select([fd], [], [], 1)
        if r:
            try:
                data = os.read(fd, 65536)
            except OSError:
                return False
            if not data:
                return False
            buf += data
            if tok in buf:
                return True
    return False
time.sleep(8)
os.write(fd, (line + "\r").encode())
ok = read_until(token.encode(), time.time() + 90)
if ok and len(sys.argv) == 10:
    ready, resume, next_line, next_token = sys.argv[6:10]
    with open(ready, "w") as receipt:
        receipt.write("ready")
    deadline = time.monotonic() + 600
    while not os.path.exists(resume) and time.monotonic() < deadline:
        time.sleep(0.1)
    ok = os.path.exists(resume)
    if ok:
        buf = b""
        os.write(fd, (next_line + "\r").encode())
        ok = read_until(next_token.encode(), time.time() + 90)
os.write(fd, b"exit\r")
time.sleep(3)
try:
    os.kill(pid, signal.SIGTERM)
except OSError:
    pass
# Reap the owned child on success and failure; do not expose terminal contents.
try:
    deadline = time.monotonic() + 3
    while os.waitpid(pid, os.WNOHANG)[0] == 0:
        if time.monotonic() >= deadline:
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)
            break
        time.sleep(0.05)
finally:
    os.close(fd)
print("TERMINAL_OK" if ok else "TERMINAL_FAIL")
sys.exit(0 if ok else 1)
PY
)
DRIVER_UPLOADED=0
cleanup_terminal() { # cleanup_terminal TARGET EXACT-NAME CHECK-ID
  local t=$1 name=$2 id=$3 t0 out status
  t0=$(now)
  if ! on "$CLIENT" "mkdir -p /tmp/$RUN_ID && cat > /tmp/$RUN_ID/session_cleanup.py" < "$HERE/session_cleanup.py"; then
    record "$id:$t" FAIL 0 "could not upload exact session cleanup helper"
    return
  fi
  out=$(on "$CLIENT" "python3 /tmp/$RUN_ID/session_cleanup.py $PB_LINUX $t $name" 2>&1); status=$?
  if [ "$status" = 0 ] && marker_present "$out" SESSION_CLEANUP_OK; then
    record "$id:$t" PASS $(( $(now)-t0 ))
  else
    record "$id:$t" FAIL $(( $(now)-t0 )) "exact terminal session cleanup was not acknowledged; output withheld"
  fi
}

test_terminal() { # test_terminal TARGET [ID-PREFIX]
  local t=$1 prefix=${2:-terminal} t0 out status marker="tm$RUN_ID$RANDOM" line
  if [ $DRIVER_UPLOADED = 0 ]; then
    printf '%s\n' "$TERM_DRIVER" | on "$CLIENT" "mkdir -p /tmp/$RUN_ID && cat > /tmp/$RUN_ID/term.py" && DRIVER_UPLOADED=1
  fi
  # The Windows terminal starts cmd.exe. Run the arithmetic in PowerShell.
  if [ "$t" = "$WINDOWS_TARGET" ]; then
    line="powershell -NoProfile -Command \"Write-Output ('$marker-'+(6*7))\""
  else
    line="echo $marker-\$((6*7))"
  fi
  t0=$(now)
  out=$(on "$CLIENT" "python3 /tmp/$RUN_ID/term.py $PB_LINUX $t smoke-$marker $(printf '%q' "$line") $marker-42" 2>&1); status=$?
  if [ "$status" = 0 ] && marker_present "$out" TERMINAL_OK; then record "$prefix:$t" PASS $(( $(now)-t0 ))
  else record_command_failure "$prefix:$t" $(( $(now)-t0 )) "$out"; fi
  cleanup_terminal "$t" "smoke-$marker" "cleanup-$prefix"
}

test_transfer() {
  local t=$1
  local name="smoke-$RUN_ID-$t.bin" t0 src_sha out dst_sha status
  t0=$(now)
  src_sha=$(on "$CLIENT" "mkdir -p /tmp/$RUN_ID && head -c 52428800 /dev/urandom > /tmp/$RUN_ID/$name && sha256sum /tmp/$RUN_ID/$name | cut -d' ' -f1")
  out=$(on "$CLIENT" "timeout 900 $PB_LINUX send /tmp/$RUN_ID/$name --to $t; echo rc=\$?" 2>&1); status=$?
  if ! command_ok "$status" "$out"; then record_command_failure "transfer:$t" $(( $(now)-t0 )) "$out"; return; fi
  case "$t" in
    "${WINDOWS_TARGET}") dst_sha=$(on "$WINDOWS_TARGET" "\$f = Get-ChildItem -Path \$HOME -Recurse -Filter '$name' -ErrorAction SilentlyContinue -Depth 3 | Select-Object -First 1; if (\$f) { (Get-FileHash \$f.FullName -Algorithm SHA256).Hash.ToLower(); Remove-Item \$f.FullName }" | tr -d '\r') ;;
    "${MACOS_TARGET}") dst_sha=$(on "$MACOS_TARGET" "f=\$(find ~ -maxdepth 3 -name '$name' 2>/dev/null | head -1); [ -n \"\$f\" ] && shasum -a 256 \"\$f\" | cut -d' ' -f1 && rm -f \"\$f\"") ;;
    *) dst_sha=$(on "$t" "f=\$(find ~ -maxdepth 3 -name '$name' -not -path '/tmp/*' 2>/dev/null | grep -v '^/tmp' | head -1); [ -n \"\$f\" ] && sha256sum \"\$f\" | cut -d' ' -f1 && rm -f \"\$f\"") ;;
  esac
  if [ -n "$dst_sha" ] && [ "$dst_sha" = "$src_sha" ]; then record "transfer:$t" PASS $(( $(now)-t0 ))
  else record "transfer:$t" FAIL $(( $(now)-t0 )) "received sha '${dst_sha:-missing}' != source"; fi
}

test_preview() { # on a Unix device: serve a marker on loopback, publish, fetch from the workspace
  local d=$1 port=$(( 18000 + RANDOM % 1000 )) marker="pv-$RUN_ID" t0 out url id status stopped
  t0=$(now)
  out=$(on "$d" "mkdir -p /tmp/$RUN_ID-pv && cd /tmp/$RUN_ID-pv && echo $marker > index.html && (nohup python3 -m http.server $port --bind 127.0.0.1 >/dev/null 2>&1 & echo \$! > srv.pid) && sleep 1 && \
    $( [ "$d" = "$MACOS_TARGET" ] && echo "$PB_MACOS" || echo "$PB_LINUX" ) preview $port --background --ttl 10m --json" 2>&1)
  status=$?
  id=$(python3 "$HERE/preview_receipt.py" id <<<"$out" 2>/dev/null)
  url=$(python3 "$HERE/preview_receipt.py" endpoint <<<"$out" 2>/dev/null)
  if [ "$status" != 0 ] || [ -z "$id" ] || [ -z "$url" ]; then record_command_failure "preview:$d" $(( $(now)-t0 )) "$out"
  else
    local body=""
    for _ in $(seq 1 12); do body=$(curl -fsS --max-time 10 "$url" 2>/dev/null) && grep -q "$marker" <<<"$body" && break; sleep 5; done
    if grep -q "$marker" <<<"$body"; then record "preview:$d" PASS $(( $(now)-t0 ))
    else record "preview:$d" FAIL $(( $(now)-t0 )) "URL did not serve marker"; fi
  fi
  if [ -n "$id" ]; then
    stopped=$(pb_on "$d" preview stop "$id" --json 2>"$(diag_file "preview-stop-$id")")
    status=$?
    if [ "$status" = 0 ] && python3 "$HERE/preview_receipt.py" stopped "$id" <<<"$stopped" >/dev/null 2>&1; then
      record "cleanup-preview:$d" PASS $(( $(now)-t0 ))
    else
      record_command_failure "cleanup-preview:$d" $(( $(now)-t0 )) "$stopped"
    fi
  else
    record "cleanup-preview:$d" FAIL $(( $(now)-t0 )) "could not identify the created preview for cleanup"
  fi
  on "$d" "kill \$(cat /tmp/$RUN_ID-pv/srv.pid) 2>/dev/null; rm -rf /tmp/$RUN_ID-pv" >/dev/null 2>&1
}

start_update_terminal() {
  local t=$1
  local before="before-$RUN_ID-$t" after="after-$RUN_ID-$t" line next
  if [ "$DRIVER_UPLOADED" = 0 ]; then
    printf '%s\n' "$TERM_DRIVER" | on "$CLIENT" "mkdir -p /tmp/$RUN_ID && cat > /tmp/$RUN_ID/term.py" || return 1
    DRIVER_UPLOADED=1
  fi
  if [ "$t" = "$WINDOWS_TARGET" ]; then
    line="\$pbSmoke = \$PID; echo $before-\$(6*7)"
    next="if (\$pbSmoke -eq \$PID) { echo $after-\$(6*7) }"
  else
    line="pb_smoke=\$\$; echo $before-\$((6*7))"
    next="[ \"\$pb_smoke\" = \"\$\$\" ] && echo $after-\$((6*7))"
  fi
  printf '%s\n' "python3 /tmp/$RUN_ID/term.py $PB_LINUX $t smoke-update-$RUN_ID '$line' $before-42 /tmp/$RUN_ID/upd-term-$t.ready /tmp/$RUN_ID/upd-term-$t.resume '$next' $after-42" | device_job "$CLIENT" "upd-term-$t"
  local deadline=$(( $(now) + 120 ))
  while [ "$(now)" -lt "$deadline" ]; do
    on "$CLIENT" "test -f /tmp/$RUN_ID/upd-term-$t.ready" && return 0
    sleep 1
  done
  return 1
}

update_target() { # update TARGET with the build in UPDATE_DIR while work is live
  local t=$1 bin dst t0 out
  case "$t" in
    "${LINUX_TARGET}") bin=pb-linux-amd64; dst=/tmp/$RUN_ID-upd ;;
    "${MACOS_TARGET}") bin=pb-darwin-arm64; dst=/tmp/$RUN_ID-upd ;;
    "${WINDOWS_TARGET}") bin=pb-windows-amd64.exe; dst="${SMOKE_WINDOWS_HOME:?set the Windows home path}/smoke-upd.exe" ;;
  esac
  [ -f "$UPDATE_DIR/$bin" ] || { record "update:$t" FAIL 0 "missing $UPDATE_DIR/$bin"; return; }
  case "$t" in
    "${LINUX_TARGET}") scp -q "${SSH_OPTS[@]}" "$UPDATE_DIR/$bin" "${SMOKE_LINUX_SSH:?set the Linux SSH login}:$dst" ;;
    "${MACOS_TARGET}") SSHPASS="$SMOKE_MACOS_PASSWORD" sshpass -e scp -q "${SSH_OPTS[@]}" "${MACOS_OPTS[@]}" "$UPDATE_DIR/$bin" "$MACOS_LOGIN:$dst" ;;
    "${WINDOWS_TARGET}") SSHPASS="$SMOKE_WINDOWS_PASSWORD" sshpass -e scp -q "${SSH_OPTS[@]}" "$UPDATE_DIR/$bin" "${SMOKE_WINDOWS_SSH:?set the Windows SSH login}:$dst" ;;
  esac
  # Verify shell identity before activation, then query that same PTY after it.
  # A terminal that never got ready is its own FAIL; the update and the ssh/exec held across it still run and report.
  local terminal_ready=1
  if ! start_update_terminal "$t"; then
    terminal_ready=0
    record "during-update-terminal:$t" FAIL 120 "terminal did not become ready before update"
    on "$CLIENT" "touch /tmp/$RUN_ID/upd-term-$t.resume" >/dev/null
    collect "reap-update-terminal:$t" "upd-term-$t" TERMINAL_OK
    cleanup_terminal "$t" "smoke-update-$RUN_ID" cleanup-update-terminal
  fi
  start_long_ssh "$t" "upd-ssh-$t" 240
  start_long_exec "$t" "upd-exec-$t" 240
  sleep 20
  t0=$(now)
  case "$t" in
    "${WINDOWS_TARGET}") out=$(pb_on "$WINDOWS_TARGET" "update --from '$dst'" 2>&1) ;;
    *) out=$(on "$t" "chmod +x $dst && $( [ "$t" = "$MACOS_TARGET" ] && echo "$PB_MACOS" || echo "$PB_LINUX" ) update --from $dst; echo rc=\$?" 2>&1) ;;
  esac
  local ver; ver=$(pb_on "$t" --version 2>&1)
  if has_version "$UPDATE_VERSION" <<<"$ver"; then record "update:$t" PASS $(( $(now)-t0 ))
  else record_command_failure "update:$t" $(( $(now)-t0 )) "$out$ver"; fi
  if [ "$terminal_ready" = 1 ]; then
    on "$CLIENT" "touch /tmp/$RUN_ID/upd-term-$t.resume" >/dev/null
    collect "during-update-terminal:$t" "upd-term-$t" TERMINAL_OK
    cleanup_terminal "$t" "smoke-update-$RUN_ID" cleanup-update-terminal
  fi
  collect "during-update-ssh:$t" "upd-ssh-$t" SSHFINAL 240
  test_terminal "$t" after-update-terminal
  test_exec "$t" after-update-exec
  collect "during-update-exec:$t" "upd-exec-$t" FINAL 240
}

# Each source gets one compressed fixture upload, shared by terminal checks.
TERMINAL_FIXTURES_READY=","
stage_terminal_fixtures() {
  local source=$1
  [[ "$TERMINAL_FIXTURES_READY" != *",$source,"* ]] || return 0
  if ! ctl "$source" "umask 077; mkdir -p /tmp/$RUN_ID; tar -xzf - -C /tmp/$RUN_ID" < "$PAPERBOAT_SMOKE_FIXTURES"; then
    return 1
  fi
  TERMINAL_FIXTURES_READY+="$source,"
}

# Main-path protocol checks run from each real client, without the long/stress
# checks when selected through --skip. Transfers require a different recipient.
test_application_pairs() {
  local kind=$1 script=$2 check=${3:-} source target id out status t0 arguments
  skipped "$kind" && return
  for source in "${TLIST[@]}"; do
    for target in "${TLIST[@]}"; do
      case "$kind" in
        transfer-multi|exec-repeat|ssh-port-change|ssh-tools|transfer-manage|exec-cancel|ssh-doctor|inbox-manage|transfer-resume|transfer-errors|transfer-large|port-names)
          [ "$source" != "$target" ] || continue ;;
        preview-manage|preview-inspect|send-self|preview-access) [ "$source" = "$target" ] || continue ;;
      esac
      id="$kind:$source-$target"
      skipped "$id" && continue
      case "$kind" in transfer-large)
        if [ "$source" = "$WINDOWS_TARGET" ] || [ "$target" = "$WINDOWS_TARGET" ]; then
          record "$id" SKIP 0 "transfer_large.py verifies on Unix receivers only; the Windows form is not written yet"
          continue
        fi ;;
      esac
      case "$kind" in ssh-port-change)
        if [ "$target" = "$MACOS_TARGET" ]; then
          record "$id" SKIP 0 "pb config set cannot run through pb exec on a Mac (login keychain locked, no login session)"
          continue
        fi
        if [ "$target" = "$WINDOWS_TARGET" ]; then
          record "$id" SKIP 0 "the saved-port bug does not reproduce with a Windows target (the check passes on the broken build too, newchecks/PORT-CHECK3-WIN.md); judged on Linux targets"
          continue
        fi ;;
      esac
      case "$kind" in transfer-manage|transfer-resume)
        if same_ct_host "$source" "$target"; then
          record "$id" SKIP 0 "two containers on one Docker host: the transfer ends before the check can interrupt it; judged on two real hosts"
          continue
        fi ;;
      esac
      t0=$(now)
      if ! stage_terminal_fixtures "$source"; then
        record "$id" FAIL 0 "could not stage compressed application fixture"
        continue
      fi
      arguments="$target"
      [ -z "$check" ] || arguments+=" --check $check"
      out=$(device_py "$source" "$script" $arguments 2>&1); status=$?
      if [ "$status" = 0 ] && python3 -c '
import json,sys
r=json.loads(sys.argv[1].splitlines()[-1]); assert r["status"]=="PASS" and r["target"]==sys.argv[2]
assert r["check"]==sys.argv[3] and r["enrollment_unchanged"] is True
' "$out" "$target" "$kind" 2>/dev/null; then
        record "$id" PASS $(( $(now)-t0 ))
      else
        record_command_failure "$id" $(( $(now)-t0 )) "$out"
      fi
    done
  done
}

# Normal behavior from each selected client to each target. Each run owns and
# cleans only its random non-default terminal, including assertion failures.
test_terminal_main_pairs() {
  local source target out status t0 monitor id staged
  for source in "${TLIST[@]}"; do
    staged=1
    stage_terminal_fixtures "$source" || staged=0
    for target in "${TLIST[@]}"; do
      id="terminal-main:$source-$target"
      skipped "$id" && continue
      if [ "$staged" = 0 ]; then
        record "$id" FAIL 0 "could not stage the compressed terminal fixture"
        continue
      fi
      monitor=htop
      [ "$target" != "$MACOS_TARGET" ] || monitor="${APPLE_HTOP:-/opt/homebrew/bin/htop}"
      monitor=$(python3 -c 'import shlex,sys; print(shlex.quote(sys.argv[1]))' "$monitor")
      t0=$(now)
      out=$(device_py "$source" terminal_lifecycle.py $target --check all --monitor-path $monitor 2>&1); status=$?
      if [ "$status" = 0 ] && python3 -c '
import json,sys
receipt=json.loads(sys.argv[1])
assert receipt["status"]=="PASS" and receipt["check"]=="terminal-all" and receipt["target"]==sys.argv[2]
# A Windows target (cmd.exe) has no job control, editor, pager or monitor: terminal_lifecycle.windows_phases is its set.
phases="input_output unicode resize colour ctrl_c ctrl_z large_paste vim less htop ctrl_d exact_session_cleanup"
if sys.argv[3]==sys.argv[4]: phases="input_output unicode resize colour ctrl_c exit exact_session_cleanup"
assert set(receipt["phases"])==set(phases.split())
' "$out" "$target" "$target" "$WINDOWS_TARGET" 2>/dev/null; then
        record "$id" PASS $(( $(now)-t0 ))
      else
        record_command_failure "$id" $(( $(now)-t0 )) "$out"
      fi
    done
  done
}

# A file dropped the moment `pb connect` starts, before the remote prompt or the file transfer is ready: it must still
# upload and be on the target byte for byte (terminal_lifecycle.py --check drop). A machine connected to itself
# transfers nothing: there pb must type the local path.
test_terminal_drop_pairs() {
  local source target out status t0 id staged same phase
  for source in "${TLIST[@]}"; do
    staged=1
    stage_terminal_fixtures "$source" || staged=0
    for target in "${TLIST[@]}"; do
      same="" phase=drop_uploaded
      [ "$source" != "$target" ] || same=--same-machine phase=drop_local_path
      id="terminal-drop:$source-$target"
      skipped "$id" && continue
      if [ "$staged" = 0 ]; then
        record "$id" FAIL 0 "could not stage the terminal fixture"
        continue
      fi
      t0=$(now)
      out=$(device_py "$source" terminal_lifecycle.py $target --check drop $same 2>&1); status=$?
      if [ "$status" = 0 ] && python3 -c '
import json,sys
receipt=json.loads(sys.argv[1].splitlines()[-1])
assert receipt["status"]=="PASS" and receipt["check"]=="terminal-drop" and receipt["target"]==sys.argv[2]
assert set(receipt["phases"])=={sys.argv[3],"exact_session_cleanup"}
' "$out" "$target" "$phase" 2>/dev/null; then
        record "$id" PASS $(( $(now)-t0 ))
      else
        record_command_failure "$id" $(( $(now)-t0 )) "$out"
      fi
    done
  done
}

# Public management commands and the local project-directory entry point.
test_terminal_commands() {
  local source target id out status t0 staged
  for source in "${TLIST[@]}"; do
    staged=1
    stage_terminal_fixtures "$source" || staged=0
    for target in "${TLIST[@]}"; do
      id="session-manage:$source-$target"
      skipped session-manage && continue
      skipped "$id" && continue
      t0=$(now)
      if [ "$staged" = 0 ]; then
        record "$id" FAIL 0 "could not stage the terminal fixture"
        continue
      fi
      out=$(device_py "$source" session_lifecycle.py $target --check manage 2>&1); status=$?
      if [ "$status" = 0 ] && python3 -c '
import json,sys
receipt=json.loads(sys.argv[1])
assert receipt["status"]=="PASS" and receipt["check"]=="session-manage" and receipt["target"]==sys.argv[2]
' "$out" "$target" 2>/dev/null; then
        record "$id" PASS $(( $(now)-t0 ))
      else
        record_command_failure "$id" $(( $(now)-t0 )) "$out"
      fi
    done
    id="terminal-new:$source"
    skipped terminal-new && continue
    skipped "$id" && continue
    t0=$(now)
    if [ "$staged" = 0 ]; then
      record "$id" FAIL 0 "could not stage the terminal fixture"
      continue
    fi
    out=$(device_py "$source" terminal_lifecycle.py $source --check main --entry new 2>&1); status=$?
    if [ "$status" = 0 ] && python3 -c '
import json,sys
receipt=json.loads(sys.argv[1])
assert receipt["status"]=="PASS" and receipt["check"]=="terminal-main"
assert receipt["entry"]=="new" and receipt["target"]==sys.argv[2]
' "$out" "$source" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 ))
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

# Menus, persistent status-bar settings, and owner-side grant lifecycle.
test_terminal_features() {
  local source target kind script id out status t0
  for source in "${TLIST[@]}"; do
    for kind in terminal-entry status-bar session-sharing-owner; do
      id="$kind:$source"
      skipped "$kind" && continue
      skipped "$id" && continue
      target=$source
      case "$kind" in
        terminal-entry) script=terminal_entry.py ;;
        status-bar) script=status_bar_lifecycle.py ;;
        session-sharing-owner) script=session_sharing_lifecycle.py ;;
      esac
      if [ "$kind" != session-sharing-owner ] && [[ ",$TARGETS," == *,$CLIENT,* && ",$TARGETS," == *,"${MACOS_TARGET}",* ]]; then
        [ "$source" != "$CLIENT" ] && target=$CLIENT || target=$MACOS_TARGET
      fi
      t0=$(now)
      if ! stage_terminal_fixtures "$source"; then
        record "$id" FAIL 0 "could not stage the terminal fixture"
        continue
      fi
      extra=""; [ "$kind" != session-sharing-owner ] || extra=" --team $SMOKE_TEAM"
      out=$(device_py "$source" "$script" $target$extra 2>&1); status=$?
      if [ "$status" = 0 ] && python3 -c '
import json,sys
receipt=json.loads(sys.argv[1].splitlines()[-1])
assert receipt["status"]=="PASS" and receipt["check"]==sys.argv[2] and receipt["target"]==sys.argv[3]
' "$out" "$kind" "$target" 2>/dev/null; then
        record "$id" PASS $(( $(now)-t0 ))
      else
        record_command_failure "$id" $(( $(now)-t0 )) "$out"
      fi
    done
  done
}

# The creator first reattaches locally; a separate enrolled device then proves
# replay and the same shell variable through its own authenticated CLI session.
test_terminal_replay() {
  local target out status t0 staged=1 id tag phase command controller_ok parent parent_status
  # The second enrolled device is the macOS target when selected, otherwise the Linux peer.
  local controller=""
  for target in "$MACOS_TARGET" "$PEER_TARGET" "$PEER"; do [[ ",$TARGETS," == *,$target,* ]] && controller=$target; done
  [[ ",$TARGETS," == *,$CLIENT,* && -n "$controller" ]] || return 0
  stage_terminal_fixtures "$CLIENT" || staged=0
  stage_terminal_fixtures "$controller" || staged=0
  for target in "${TLIST[@]}"; do
    id="terminal-replay:$target"
    skipped "$id" && continue
    if [ "$staged" = 0 ]; then
      record "$id" FAIL 0 "could not stage the cross-device fixture"
      continue
    fi
    t0=$(now); tag="terminal-replay-$target"; controller_ok=0
    printf '%s\n' "python3 /tmp/$RUN_ID/session_lifecycle.py $target --check cross && echo TERMINAL_REPLAY_OK" | device_job "$CLIENT" "$tag"
    phase=$(ctl "$CLIENT" "python3 /tmp/$RUN_ID/session_controller.py wait --job /tmp/$RUN_ID/$tag" 2>&1); status=$?
    out="$phase"
    if [ "$status" = 0 ]; then
      command=$(python3 "$HERE/session_controller.py" command --phase "$phase" --script "/tmp/$RUN_ID/session_lifecycle.py")
      out=$(ctl "$controller" "$command" 2>&1); status=$?
      if [ "$status" = 0 ] && python3 -c '
import json,sys
receipt=json.loads(sys.argv[1])
assert receipt["check"]=="session-resume" and receipt["status"]=="PASS" and receipt["target"]==sys.argv[2]
assert receipt["same_shell"] is True and receipt["replayed_output"] is True
' "$out" "$target" 2>/dev/null; then
        controller_ok=1
      fi
      command=$(python3 "$HERE/session_controller.py" signal --phase "$phase" --success "$controller_ok")
      ctl "$CLIENT" "$command" >/dev/null 2>&1 || controller_ok=0
    fi
    parent=$(ctl "$CLIENT" "python3 /tmp/$RUN_ID/session_controller.py finish --job /tmp/$RUN_ID/$tag" 2>&1); parent_status=$?
    if [ "$controller_ok" = 1 ] && command_ok "$parent_status" "$parent" && marker_present "$parent" TERMINAL_REPLAY_OK; then
      record "$id" PASS $(( $(now)-t0 ))
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out
$parent"
    fi
  done
}


test_private_access() {
  local kind source target id tag phase output parent command success status t0
  for kind in access-machine private-address private-https; do
    skipped "$kind" && continue
    for source in "${TLIST[@]}"; do
      for target in "${TLIST[@]}"; do
        id="$kind:$source-$target"
        skipped "$id" && continue
        t0=$(now); tag="$kind-$source-$target"; success=0
        if ! stage_terminal_fixtures "$source" || ! stage_terminal_fixtures "$target"; then
          record "$id" FAIL 0 "could not stage compressed private TCP fixture"
          continue
        fi
        printf '%s\n' "python3 /tmp/$RUN_ID/private_access.py origin --target $target --check $kind && echo PRIVATE_ORIGIN_OK" | device_job "$target" "$tag"
        phase=$(ctl "$target" "python3 /tmp/$RUN_ID/session_controller.py wait --job /tmp/$RUN_ID/$tag --expected-state private_access_required" 2>&1); status=$?
        output="$phase"
        if [ "$status" = 0 ]; then
          command=$(python3 -c 'import shlex,sys;print(shlex.join(["python3",sys.argv[2],"probe","--phase",sys.argv[1],"--check",sys.argv[3]]))' "$phase" "/tmp/$RUN_ID/private_access.py" "$kind")
          output=$(ctl "$source" "$command" 2>&1); status=$?
          if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1]);assert r["status"]=="PASS" and r["check"]==sys.argv[2] and r["target"]==sys.argv[3] and r["exact_bytes"] and r["enrollment_unchanged"];assert r["trusted_https"] if sys.argv[2]=="private-https" else r["half_close"]' "$output" "$kind" "$target" 2>/dev/null; then success=1; fi
          command=$(python3 "$HERE/session_controller.py" signal --phase "$phase" --success "$success" --expected-state private_access_required)
          ctl "$target" "$command" >/dev/null 2>&1 || success=0
        fi
        parent=$(ctl "$target" "python3 /tmp/$RUN_ID/session_controller.py finish --job /tmp/$RUN_ID/$tag" 2>&1); status=$?
        if [ "$success" = 1 ] && command_ok "$status" "$parent" && marker_present "$parent" PRIVATE_ORIGIN_OK; then
          if [ "$kind" = private-https ]; then
            record "$id" PASS $(( $(now)-t0 )) "both private URL forms; OS-trusted TLS and normal DNS; exact response"
          else
            record "$id" PASS $(( $(now)-t0 )) "exact binary bytes; TCP half-close; origin and forward cleaned"
          fi
        else
          record_command_failure "$id" $(( $(now)-t0 )) "$output
$parent"
        fi
      done
    done
  done
}

test_inbox_approval() {
  skipped inbox-approval && return
  local device id tag source_id phase output parent command success status t0
  if ! stage_terminal_fixtures "$TEAMMATE"; then
    for device in "${TLIST[@]}"; do skipped "inbox-approval:$device" || record "inbox-approval:$device" FAIL 0 "could not stage teammate source"; done
    return
  fi
  if ! source_id=$(on "$TEAMMATE" "python3 -c 'import sys;sys.path.insert(0,\"/tmp/$RUN_ID\");from install_lifecycle import registration;r=registration();print(r[\"machine_id\"],r[\"account_id\"])'") || ! [[ "$source_id" =~ ^[A-Za-z0-9_-]{3,128}\ [A-Za-z0-9_-]{3,128}$ ]]; then
    for device in "${TLIST[@]}"; do skipped "inbox-approval:$device" || record "inbox-approval:$device" FAIL 0 "teammate source identity unavailable"; done
    return
  fi
  for device in "${TLIST[@]}"; do
    id="inbox-approval:$device"
    skipped "$id" && continue
    t0=$(now); tag="inbox-approval-$device"; success=0
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage recipient fixture"
      continue
    fi
    printf '%s\n' "python3 /tmp/$RUN_ID/inbox_approval.py --team $SMOKE_TEAM --source-machine-id ${source_id% *} --source-account-id ${source_id#* } && echo INBOX_APPROVAL_OK" | device_job "$device" "$tag"
    phase=$(ctl "$device" "python3 /tmp/$RUN_ID/session_controller.py wait --job /tmp/$RUN_ID/$tag --expected-state inbox_sender_required" 2>&1); status=$?
    output="$phase"
    if [ "$status" = 0 ]; then
      command=$(python3 -c 'import shlex,sys;print(shlex.join(["python3",sys.argv[2],"--phase",sys.argv[1]]))' "$phase" "/tmp/$RUN_ID/inbox_sender.py")
      output=$(on "$TEAMMATE" "timeout 400 $command" 2>&1); status=$?
      if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1]);assert r["check"]=="inbox-sender" and r["status"]=="PASS" and r["approval_acknowledged"] and r["decline_acknowledged"]' "$output" 2>/dev/null; then success=1; fi
      command=$(python3 "$HERE/session_controller.py" signal --phase "$phase" --success "$success" --expected-state inbox_sender_required)
      ctl "$device" "$command" >/dev/null 2>&1 || success=0
    fi
    parent=$(ctl "$device" "python3 /tmp/$RUN_ID/session_controller.py finish --job /tmp/$RUN_ID/$tag" 2>&1); status=$?
    if [ "$success" = 1 ] && command_ok "$status" "$parent" && marker_present "$parent" INBOX_APPROVAL_OK; then
      record "$id" PASS $(( $(now)-t0 )) "independent teammate; approve delivers exact bytes; decline publishes nothing"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$output
$parent"
    fi
  done
}

test_local_access_settings() {
  skipped local-access-settings && return
  local device id out status t0 password
  for device in "${TLIST[@]}"; do
    id="local-access-settings:$device"
    skipped "$id" && continue
    t0=$(now)
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage local settings fixture"
      continue
    fi
    password="${SMOKE_LINUX_PASSWORD:-}"
    [ "$device" != "$MACOS_TARGET" ] || password="$SMOKE_MACOS_PASSWORD"
    out=$(printf '%s\n' "$password" | device_py "$device" local_access_settings.py 2>&1); status=$?
    if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1]);assert r["check"]=="local-access-settings" and r["status"]=="PASS" and r["domain_set_reset"] and r["enrollment_preserved"]' "$out" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 )) "domain set/reset; original domain restored"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

# Operator-side edge checks (run from this host against the live admin API; no device). The operator credential is a file
# (SMOKE_OPERATOR_CRED: line 1 email, line 2 password, line 3 base32 authenticator key) that is never printed; SMOKE_OPERATOR_API is
# the server API base URL. One row per region, so each region with two edges is judged on its own (Mumbai, Europe):
#   region-drain:REGION   SMOKE_REGION_DRAIN_FILE, one line per region, tab separated: REGION, NODE_ID=IP,NODE_ID=IP (the region's two
#                         edges), PREVIEW_URL (a preview served by a paired machine), MARKER (text its server answers).
#                         Drain moves the workspaces' machines to the other edge, previews keep serving, resume restores
#                         (region_drain.py).
#   forward-live:REGION   SMOKE_FORWARD_LIVE_FILE, one line per region, tab separated: REGION, NODE_ID=IP,NODE_ID=IP, then optional
#                         NAME=NODE_ID,NAME=NODE_ID (publication names and the edge holding each one's carrier). A request that hits
#                         the edge not holding the route is forwarded to the holder and served (forward_live.py).
# A region with fewer than two edges (not enrolled or not ready yet) or unset configuration records SKIP with the reason.
operator_edge_check() { # operator_edge_check GROUP SCRIPT-NAME FILE-VARIABLE
  local group=$1 script=$2 file=${!3:-} region rest id t0 out status line reason
  skipped "$group" && return
  if [ -z "${SMOKE_OPERATOR_API:-}" ] || [ -z "${SMOKE_OPERATOR_CRED:-}" ] || [ -z "$file" ] || [ ! -r "$file" ]; then
    record "$group" SKIP 0 "set SMOKE_OPERATOR_API, SMOKE_OPERATOR_CRED and $3 (a readable file, one region per line) to run it"
    return
  fi
  while IFS=$'\t' read -r region nodes a b || [ -n "$region" ]; do
    case "$region" in ''|'#'*) continue ;; esac
    id="$group:$region"
    skipped "$id" && continue
    t0=$(now)
    local args=(--api "$SMOKE_OPERATOR_API" --cred "$SMOKE_OPERATOR_CRED") node
    IFS=, read -ra list <<<"$nodes"
    if [ "$group" = region-drain ]; then
      for node in "${list[@]}"; do args+=(--node "$node"); done
      args+=(--preview-url "$a" --marker "$b")
    else
      for node in "${list[@]}"; do args+=(--edge "$node"); done
      IFS=, read -ra pubs <<<"$a"
      for node in "${pubs[@]}"; do [ -z "$node" ] || args+=(--publication "$node"); done
    fi
    out=$(python3 "$HERE/$script" "${args[@]}" 2>&1); status=$?
    line=$(tail -n 1 <<<"$out")
    if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1]);assert r["ok"] and r.get("skipped")' "$line" 2>/dev/null; then
      reason=$(python3 -c 'import json,sys;print(json.loads(sys.argv[1])["reason"])' "$line")
      record "$id" SKIP $(( $(now)-t0 )) "$reason"
    elif [ "$status" = 0 ] && grep -q '^SKIP  forward-live  ' <<<"$out"; then
      record "$id" SKIP $(( $(now)-t0 )) "$(grep -m1 '^SKIP  forward-live  ' <<<"$out" | cut -c21-)"
    elif [ "$status" = 0 ] && [ "$group" = region-drain ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1]);assert r["ok"]' "$line" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 )) "drain: machines move to the other edge, previews keep serving, resume restores"
    elif [ "$status" = 0 ] && [ "$group" = forward-live ]; then
      record "$id" PASS $(( $(now)-t0 )) "a request to the edge without the route is forwarded and served"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done < "$file"
}
test_region_drain() { operator_edge_check region-drain region_drain.py SMOKE_REGION_DRAIN_FILE; }
test_forward_live() { operator_edge_check forward-live forward_live.py SMOKE_FORWARD_LIVE_FILE; }

# carrier-throughput:DEVICE: the carrier's PR-06 budget on real hardware. The connector's own test (one QUIC stream at 50 ms
# RTT, sender + delay line + receiver on the device) is cross-built, copied over and run with GITHUB_ACTIONS unset, so it
# asserts the full 150 Mbit/s that shared CI runners only floor. Not a container device: it shares its host's cores.
test_carrier_throughput() {
  skipped carrier-throughput && return
  local device id t0 out goos=linux dest ext="" run
  for device in "${TLIST[@]}"; do
    id="carrier-throughput:$device"
    skipped "$id" && continue
    if ct_of "$device" >/dev/null; then record "$id" SKIP 0 "container device: judged on its real host"; continue; fi
    t0=$(now)
    case "$device" in "${MACOS_TARGET}") goos=darwin ;; "${WINDOWS_TARGET}") goos=windows; ext=.exe ;; *) goos=linux; ext="" ;; esac
    run=$(mktemp -d); dest=/tmp/$RUN_ID-carrier$ext
    [ "$device" != "$WINDOWS_TARGET" ] || dest="${SMOKE_WINDOWS_HOME:?set the Windows home path}/smoke-carrier.exe"
    if ! (cd "$HERE/../../cli" && CGO_ENABLED=0 GOOS=$goos GOARCH=$([ "$goos" = darwin ] && echo arm64 || echo amd64) \
        go test -c -o "$run/carrier$ext" ./internal/hostruntime/connector) 2>"$run/build.log"; then
      record "$id" FAIL $(( $(now)-t0 )) "test binary did not build: $(tail -c 200 "$run/build.log")"; rm -rf "$run"; continue
    fi
    case "$device" in
      "${MACOS_TARGET}") SSHPASS="$SMOKE_MACOS_PASSWORD" sshpass -e scp -q "${SSH_OPTS[@]}" "${MACOS_OPTS[@]}" "$run/carrier" "$MACOS_LOGIN:$dest" ;;
      "${WINDOWS_TARGET}") SSHPASS="$SMOKE_WINDOWS_PASSWORD" sshpass -e scp -q "${SSH_OPTS[@]}" "$run/carrier$ext" "${SMOKE_WINDOWS_SSH:?set the Windows SSH login}:$dest" ;;
      "${LINUX_TARGET}") scp -q "${SSH_OPTS[@]}" "$run/carrier" "${SMOKE_LINUX_SSH:?set the Linux SSH login}:$dest" ;;
      "${MEMBER_TARGET}") scp -q "${SSH_OPTS[@]}" "$run/carrier" "${SMOKE_MEMBER_SSH:?set the teammate SSH login}:$dest" ;;
      "${PEER_TARGET}") SSHPASS="$SMOKE_LINUX_PEER_PASSWORD" sshpass -e scp -q "${SSH_OPTS[@]}" "$run/carrier" "${SMOKE_LINUX_PEER_SSH:?set the Linux peer SSH login}:$dest" ;;
    esac
    rm -rf "$run"
    if [ "$device" = "$WINDOWS_TARGET" ]; then
      # PowerShell splits an unquoted -test.run at the dot ('flag provided but not defined: -test'): every flag is one quoted word.
      out=$(on "$WINDOWS_TARGET" "& '$dest' '-test.run=^TestQUICCarrierStreamHoldsTheBudgetAtRealRTT\$' '-test.v' '-test.count=1' '-test.timeout=10m'; Remove-Item -Force '$dest'" 2>&1)
    else
      out=$(on "$device" "chmod +x $dest && $dest -test.run '^TestQUICCarrierStreamHoldsTheBudgetAtRealRTT\$' -test.v -test.count=1 -test.timeout=10m; rm -f $dest" 2>&1)
    fi
    if grep -q -- '--- PASS: TestQUICCarrierStreamHoldsTheBudgetAtRealRTT' <<<"$out"; then
      record "$id" PASS $(( $(now)-t0 ))
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

test_reset_lifecycle() {
  skipped reset-lifecycle && return
  local device id out status t0 password
  for device in "${TLIST[@]}"; do
    id="reset-lifecycle:$device"
    skipped "$id" && continue
    t0=$(now)
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage the reset fixture"
      continue
    fi
    password=""
    [ "$device" != "$MACOS_TARGET" ] || password="$SMOKE_MACOS_PASSWORD"
    # Phase 1 resets and interrupts the first pair; a reset signs the device out, so ANOTHER device of the account
    # lists machines: the old record, its name and its local address must still be there (make-before-break).
    out=$(printf '%s\n' "$password" | device_py "$device" reset_lifecycle.py reset 2>&1); status=$?
    checker=$CLIENT; [ "$checker" != "$device" ] || checker=$PEER
    if [ "$status" = 0 ]; then
      listing=$(on "$checker" "~/.local/bin/pb machine list --all --json" 2>&1)
      # The machine list is ~160 KB: as an argument it exceeds Linux's 128 KB per-argument limit, so it goes on stdin.
      printf '%s\n' "$listing" | python3 -c 'import json,sys;r=json.loads(sys.argv[1].splitlines()[-1]);m=[x for x in json.load(sys.stdin)["machines"] if x["id"]==r["old_machine_id"]];assert r["assigned_ip"] and m and m[0]["alias"]==r["alias"] and m[0].get("assigned_ip")==r["assigned_ip"]' "$out" 2>/dev/null || { status=1; out="a failed pair after reset lost the old record, its name or its address: $out"; }
    fi
    [ "$status" != 0 ] || { out=$(printf '%s\n' "$password" | device_py "$device" reset_lifecycle.py pair 2>&1); status=$?; }
    if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1]);assert r["check"]=="reset-lifecycle" and r["status"]=="PASS" and r["old_record_removed"] and r["local_address_kept"] and r["new_record_same_alias"] and r["inbox_preserved"]' "$out" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 )) "failed pair after reset kept the old record, name and address; then reset + pair: same name and local address, old record removed, Inbox kept"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

# Tunnel domains (C089, C100-C105, C123) need the test zone's DNS records from the fixtures endpoint: runs only when
# FINAL_FIXTURES_URL, FINAL_FIXTURES_TOKEN_FILE (a local file, never printed) and SMOKE_DNS_ZONE are set. The token is copied to
# the device for the run and removed with it.
test_tunnel_domain() {
  skipped tunnel-domain && return
  [ -n "${FINAL_FIXTURES_TOKEN_FILE:-}" ] && [ -n "${FINAL_FIXTURES_URL:-}" ] && [ -n "${SMOKE_DNS_ZONE:-}" ] || return 0
  local device id out status t0
  for device in "${TLIST[@]}"; do
    id="tunnel-domain:$device"
    skipped "$id" && continue
    t0=$(now)
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage the device fixture"
      continue
    fi
    on "$device" "umask 077; cat > /tmp/$RUN_ID/fixtures-token" < "$FINAL_FIXTURES_TOKEN_FILE"
    out=$(device_py "$device" tunnel_domain.py --fixtures-url $FINAL_FIXTURES_URL --fixtures-token-file /tmp/$RUN_ID/fixtures-token --zone $SMOKE_DNS_ZONE 2>&1); status=$?
    on "$device" "rm -f /tmp/$RUN_ID/fixtures-token" >/dev/null 2>&1
    if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);assert r["check"]=="tunnel-domain" and r["status"]=="PASS" and r["domain_add_list_instructions_verify_remove"] and r["ephemeral_start_stop"] and r["served_over_https"] and r["enrollment_preserved"]' "$out" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 )) "C089 C100-C105 C123: domain add/list/instructions/verify/serve/remove, ephemeral start/stop"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

# Release loop: update N-1 -> N and N -> N-1 on one device, both ending ready with a matched guard version.
# Runs only when SMOKE_XBUILD_PREV / SMOKE_XBUILD_CUR (local pb files) and their reported versions
# SMOKE_XBUILD_PREV_VERSION / SMOKE_XBUILD_CUR_VERSION are set; it ends on the previous build, so run it last
# on a device that is allowed to move builds (a disposable container).
test_update_crossbuild() {
  skipped update-crossbuild && return
  [ -n "${SMOKE_XBUILD_PREV:-}" ] && [ -n "${SMOKE_XBUILD_CUR:-}" ] || return 0
  local device id out status t0
  for device in "${TLIST[@]}"; do
    id="update-crossbuild:$device"
    skipped "$id" && continue
    t0=$(now)
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage the device fixture"
      continue
    fi
    on "$device" "umask 077; cat > /tmp/$RUN_ID/xbuild-prev; chmod 755 /tmp/$RUN_ID/xbuild-prev" < "$SMOKE_XBUILD_PREV"
    on "$device" "umask 077; cat > /tmp/$RUN_ID/xbuild-cur; chmod 755 /tmp/$RUN_ID/xbuild-cur" < "$SMOKE_XBUILD_CUR"
    out=$(on "$device" "cd /tmp/$RUN_ID && python3 update_crossbuild.py --previous /tmp/$RUN_ID/xbuild-prev --previous-version ${SMOKE_XBUILD_PREV_VERSION:?} --current /tmp/$RUN_ID/xbuild-cur --current-version ${SMOKE_XBUILD_CUR_VERSION:?} ${SMOKE_XBUILD_PING:+--ping-target $SMOKE_XBUILD_PING}" 2>&1); status=$?
    if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);assert r["check"]=="update-crossbuild" and r["status"]=="PASS" and r["guard_version_matched"] and r["enrollment_preserved"]' "$out" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 )) "update $SMOKE_XBUILD_PREV_VERSION -> $SMOKE_XBUILD_CUR_VERSION -> $SMOKE_XBUILD_PREV_VERSION: ready both ways, guard version matched"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

# F10-01: set/list/unset of personal values and per-machine overrides reach new execs and terminals, never logged.
# Runs only when SMOKE_ENV_VAULT_FILE (an owner-only file with the ENV vault password) is set; the target is the
# next device of the run (a second machine of the same account), so a run needs two devices.
test_env_scopes() {
  skipped env-scopes && return
  [ -n "${SMOKE_ENV_VAULT_FILE:-}" ] || return 0
  local device id out status t0 target index=0
  for device in "${TLIST[@]}"; do
    id="env-scopes:$device"
    index=$((index+1))
    skipped "$id" && continue
    target=${TLIST[$((index % ${#TLIST[@]}))]}
    t0=$(now)
    if [ "$target" = "$device" ]; then
      record "$id" FAIL 0 "needs a second machine of the account as the target; run with two devices"
      continue
    fi
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage the device fixture"
      continue
    fi
    on "$device" "umask 077; cat > /tmp/$RUN_ID/env-vault.pw" < "$SMOKE_ENV_VAULT_FILE"
    out=$(on "$device" "cd /tmp/$RUN_ID && python3 env_scopes.py $target --password-file /tmp/$RUN_ID/env-vault.pw; rc=\$?; rm -f /tmp/$RUN_ID/env-vault.pw; exit \$rc" 2>&1); status=$?
    if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);assert r["check"]=="env-scopes" and r["status"]=="PASS" and r["personal_in_exec_and_terminal"] and r["override_isolated_to_machine"] and r["unset_restores_and_removes"] and r["never_in_output_or_diagnostics"]' "$out" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 )) "personal and per-machine values in new exec and terminal on $target, override not leaked, unset removes, never in output or diagnostics"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

# Rows that update an official install from R1 (SMOKE_RELEASE_OLD) to R2 (SMOKE_RELEASE_NEW), two releases cut from the same
# code. Without both there is no older release of this code to start from: the row reports NOT RUN and says so, else it says what
# is still missing.
release_gap() { # release_gap WHAT_ELSE_IS_MISSING
  if [ -n "${SMOKE_RELEASE_OLD:-}" ] && [ -n "${SMOKE_RELEASE_NEW:-}" ]; then echo "$1"
  else echo "no older official release of the current code (SMOKE_RELEASE_OLD and SMOKE_RELEASE_NEW are not both set)"; fi
}

# F14-06: an official install updates itself at the configured time. Runs only when SMOKE_SCHEDULED_UPDATE=1 and
# the device is a paired official install older than the newest official release (it takes about 10 minutes);
# SMOKE_UPDATE_PEER names a second machine that exchanges files with it during and after the activation.
test_update_scheduled() {
  skipped update-scheduled && return
  [ "${SMOKE_SCHEDULED_UPDATE:-}" = 1 ] || { record update-scheduled "NOT RUN" 0 "$(release_gap "the device is not a paired official install on SMOKE_RELEASE_OLD (SMOKE_SCHEDULED_UPDATE=1)")"; return 0; }
  [ -n "${SMOKE_UPDATE_PEER:-}" ] || { record update-scheduled "NOT RUN" 0 "$(release_gap "SMOKE_UPDATE_PEER (a second paired Unix machine to exchange files with during the update) is not set")"; return 0; }
  local device id out status t0
  for device in "${TLIST[@]}"; do
    id="update-scheduled:$device"
    skipped "$id" && continue
    t0=$(now)
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage the device fixture"
      continue
    fi
    out=$(device_py "$device" update_scheduled.py --me "$(printf %q "$device")" --peer "$(printf %q "$SMOKE_UPDATE_PEER")" 2>&1); status=$?  # Windows: on this host
    if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);assert r["check"]=="update-scheduled" and r["status"]=="PASS" and r["disabled_stayed_put"] and r["settings_restored"] and r["transfers_both_ways"]' "$out" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 )) "disabled stayed put; at the configured time the machine reached $(python3 -c 'import json,sys;print(json.loads(sys.argv[1].strip().splitlines()[-1])["to"])' "$out") by itself; files arrived both ways during and after activation; doctor healthy; settings restored"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

# F14-06b: a signed release waits for the update window (no install right after an install, an updater restart or a
# manual pb update --from) and a missed window catches up on wake (update_window_hold.py; smoke 11-26 mp5/lp12).
# Runs only when SMOKE_UPDATE_WINDOW names the scenario (hold or missed) for this shard's device (Unix or the Windows target), a paired official
# install of SMOKE_RELEASE_OLD; it waits (SMOKE_UPDATE_WINDOW_WAIT s, default 3600) for SMOKE_RELEASE_NEW to be published.
# hold leaves the machine a custom install: give each scenario its own device.
test_update_window() {
  # the listed id carries the scenario (update-window-hold:DEVICE): either group selects the row
  [[ ",$SKIP," != *",update-window,"* && ",$SKIP," != *",update-window-${SMOKE_UPDATE_WINDOW:-},"* ]] || return 0
  skipped update-window && skipped "update-window-${SMOKE_UPDATE_WINDOW:-}" && return
  case "${SMOKE_UPDATE_WINDOW:-}" in
    hold|missed) ;;
    *) record update-window "NOT RUN" 0 "$(release_gap "no scenario for this shard's device (SMOKE_UPDATE_WINDOW=hold or missed)")"; return 0 ;;
  esac
  [ -n "${SMOKE_RELEASE_OLD:-}" ] && [ -n "${SMOKE_RELEASE_NEW:-}" ] || { record update-window "NOT RUN" 0 "$(release_gap "the releases are not set")"; return 0; }
  local device id out status t0 scenario=$SMOKE_UPDATE_WINDOW
  for device in "${TLIST[@]}"; do
    id="update-window-$scenario:$device"
    skipped "$id" && continue
    t0=$(now)
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage the device fixture"
      continue
    fi
    out=$(device_py "$device" update_window_hold.py --scenario $scenario --installed "$(printf %q "$SMOKE_RELEASE_OLD")" --latest "$(printf %q "$SMOKE_RELEASE_NEW")" --wait-latest "${SMOKE_UPDATE_WINDOW_WAIT:-3600}" 2>&1); status=$?
    # a missed row freezes the updater: wake it whatever happened to the row (killed by a timeout included)
    [ "$scenario" != missed ] || device_py "$device" update_window_hold.py --scenario wake --installed - --latest - >"$(diag_file "wake-$device")" 2>&1 || true
    if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);assert r["check"]=="update-window-"+sys.argv[2] and r["status"]=="PASS" and r["samples"];assert sys.argv[2]!="hold" or r["stayed_on"]==r["installed"];assert sys.argv[2]!="missed" or r["samples"][-1]["version"]==r["latest"]' "$out" "$scenario" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 )) "$(python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);print(("official %s stayed put to 1 min before the %s window through an updater restart and a failed pb update --from; custom after a same-version --from, also past the window" % (r["installed"], r["window"])) if "stayed_on" in r else ("asleep across the %s window; %s installed %d s after waking" % (r["window"], r["latest"], r["seconds_to_catch_up"])))' "$out")"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

# AU4: a fresh install of SMOKE_RELEASE_OLD after SMOKE_RELEASE_NEW is Latest keeps OLD until the next window (fixture_checks.py
# fresh-install-window: its own container on SMOKE_AU4_HOST, in a zone whose 04:00 window passed). Only when SMOKE_AU4=1.
test_update_fresh_install() {
  skipped fresh-install-window && return
  [ "${SMOKE_AU4:-}" = 1 ] || { record fresh-install-window "NOT RUN" 0 "$(release_gap "not this shard (SMOKE_AU4=1)")"; return 0; }
  fixture_check fresh-install-window
}

# F14-07: a minimum supported version blocks an old official build, never a custom build. Runs against STAGING only (never
# production) and only when SMOKE_STAGING_FLOOR_CRED (the staging operator credential file), SMOKE_STAGING_OFFICIAL and
# SMOKE_STAGING_CUSTOM (two staging machines: an official build and a dev build, containers on the staging docker host)
# are set. It runs on this host, not on a device; the floor is cleared on every exit path.
test_update_floor() {
  skipped update-floor && return
  [ -n "${SMOKE_STAGING_FLOOR_CRED:-}" ] && [ -n "${SMOKE_STAGING_OFFICIAL:-}" ] && [ -n "${SMOKE_STAGING_CUSTOM:-}" ] || { record update-floor "NOT RUN" 0 "$(release_gap "the staging fixture is not set (SMOKE_STAGING_FLOOR_CRED, SMOKE_STAGING_OFFICIAL on SMOKE_RELEASE_OLD, SMOKE_STAGING_CUSTOM)")"; return 0; }
  local id=update-floor t0 out status floor=${SMOKE_STAGING_FLOOR:-${SMOKE_RELEASE_NEW:-}}  # the floor is R2: R1 is refused
  t0=$(now)
  out=$(${SMOKE_UPDATE_FLOOR_CMD:-python3 "$HERE/update_floor.py"} --cred "$SMOKE_STAGING_FLOOR_CRED" --official "$SMOKE_STAGING_OFFICIAL" --custom "$SMOKE_STAGING_CUSTOM" ${floor:+--floor $floor} 2>&1); status=$?
  if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);assert r["check"]=="update-floor" and r["status"]=="PASS" and r["custom_unaffected"] and r["floor_cleared"] and len(r["refused"])==3' "$out" 2>/dev/null; then
    record "$id" PASS $(( $(now)-t0 )) "staging floor: old official build refused (machine list, session list, exec) with the update message, custom build unaffected, floor cleared and the official build works again"
  else
    record_command_failure "$id" $(( $(now)-t0 )) "$out"
  fi
}

# Runs only when SMOKE_FRESH_HOST (a Linux VM with Docker, image test-systemd, and a signed-in `pb` user)
# and SMOKE_FRESH_BINARY (the linux-amd64 build under test) are set: a FRESH pair, then `pb access machine` to it
# with no daemon restart (the private-access P0 of 2026-10-26 showed only on freshly paired machines).
test_fresh_pair_access() {
  skipped fresh-pair-access && return
  [ -n "${SMOKE_FRESH_HOST:-}" ] && [ -n "${SMOKE_FRESH_BINARY:-}" ] || return 0
  local out status t0
  t0=$(now)
  out=$("$HERE/fresh_pair_access.sh" "$SMOKE_FRESH_HOST" "$SMOKE_FRESH_BINARY" 2>&1); status=$?
  if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);assert r["check"]=="fresh-pair-access" and r["status"]=="PASS"' "$out" 2>/dev/null; then
    record fresh-pair-access PASS $(( $(now)-t0 )) "fresh pair on $SMOKE_FRESH_HOST, then pb access machine reached the origin"
  else
    record_command_failure fresh-pair-access $(( $(now)-t0 )) "$out"
  fi
}

# Runs only when SMOKE_FRESH_HOST and SMOKE_FRESH_BINARY are set (as fresh-pair-access): two FRESH token-enrolled containers, no login,
# no ssh key or agent on the client; pb ssh, pb scp and pb rsync reach the target by alias, name and machine id, hashes verified on the target.
test_fresh_token_ssh_tools() {
  skipped fresh-token-ssh-tools && return
  [ -n "${SMOKE_FRESH_HOST:-}" ] && [ -n "${SMOKE_FRESH_BINARY:-}" ] || return 0
  local out status t0
  t0=$(now)
  out=$("$HERE/fresh_token_ssh_tools.sh" "$SMOKE_FRESH_HOST" "$SMOKE_FRESH_BINARY" 2>&1); status=$?
  if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);assert r["check"]=="fresh-token-ssh-tools" and r["status"]=="PASS"' "$out" 2>/dev/null; then
    record fresh-token-ssh-tools PASS $(( $(now)-t0 )) "token-only client with no ssh key or agent: ssh, scp and rsync by alias, name and machine id, hashes verified on the target"
  else
    record_command_failure fresh-token-ssh-tools $(( $(now)-t0 )) "$out"
  fi
}

# Runs only when SMOKE_FRESH_HOST and SMOKE_FRESH_BINARY are set: a fresh container is installed, paired and uninstalled (uninstall_fresh.py);
# the second form first plants foreign files in every Paperboat directory, which the uninstall must list in left_in_place and leave untouched.
test_uninstall_fresh() {
  local id=$1 flag=${2:-} out status t0
  skipped "$id" && return
  [ -n "${SMOKE_FRESH_HOST:-}" ] && [ -n "${SMOKE_FRESH_BINARY:-}" ] || return 0
  t0=$(now)
  out=$(python3 "$HERE/uninstall_fresh.py" "$SMOKE_FRESH_HOST" "$SMOKE_FRESH_BINARY" $flag 2>"$(diag_file "uninstall-fresh-$id")"); status=$?
  if [ "$status" = 0 ] && python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);assert r["status"]=="PASS" and not r["leftovers"]' "$out" 2>/dev/null; then
    record "$id" PASS $(( $(now)-t0 )) "fresh container: uninstall left nothing${flag:+ but the planted foreign files}, reinstall healthy"
  else
    record_command_failure "$id" $(( $(now)-t0 )) "$out"
  fi
}

# team-lifecycle / team-roles need a controlled teammate profile (a second signed-in account, teammate_profile.py)
# on the device that runs them. The --teammate device (default: configured teammate) is the fixture team's independent teammate
# and runs both checks in the member role; every other device of the run runs them in the owner role, a container
# too when its teammate profile is signed in. A run therefore always covers both roles.
team_check_devices() { # sets TEAM_DEVICES: where team-lifecycle and team-roles run
  local device
  TEAM_DEVICES=()
  for device in "${TLIST[@]}"; do
    # A container runs them only with its own signed-in teammate profile (teammate_profile.py).
    ! ct_of "$device" >/dev/null || on "$device" 'test -s "$HOME/.local/state/paperboat/device-smoke/teammate/config/paperboat/config.json"' \
      >/dev/null 2>&1 || continue
    TEAM_DEVICES+=("$device")
  done
  [[ " ${TEAM_DEVICES[*]:-} " == *" $TEAMMATE "* ]] || TEAM_DEVICES+=("$TEAMMATE")
}

test_team_checks() {
  local spec group script flags
  for spec in "team-lifecycle team_lifecycle.py" "team-roles team_lifecycle.py --roles"; do
    set -- $spec; group=$1; script=$2; flags=${3:-}
    skipped "$group" && continue
    team_check_devices
    test_device_application "$group" "$script" "$flags" "${TEAM_DEVICES[@]}"
  done
}

# ---------------------------------------------------------------- sign-in preflight
# profile_preflight.py: before any check, every profile a requested row needs answers a server call (`team list`; `auth
# status` also says signed in for an expired session). A row that needs a signed-out profile is a FAIL row naming it and
# the command that signs it in, and its check does not run. Nothing is signed in here.
signin_probe() { # signin_probe DEVICE default|teammate: sets SIGNIN_DETAIL, empty when the server answered
  local key="$1 $2" flags where out line=""
  if [ -z "${SIGN_INS[$key]+x}" ]; then
    flags="--machine $(printf %q "$1")"
    if where=$(ct_of "$1"); then flags+=" --container $(printf %q "$where") --container-user $(printf %q "${CT_USER:-pbt}")"; fi
    [ "$1" != "${WINDOWS_TARGET:-}" ] || flags+=" --windows-install-json $(printf %q "$WINDOWS_INSTALL_JSON")"
    if stage_terminal_fixtures "$1" && out=$(device_py "$1" profile_preflight.py "$flags $(printf %q "$2")" </dev/null 2>&1); then
      line=$(tr -d '\r' <<<"$out" | sed -n "s/^PROFILE $2 //p" | tail -n 1)
    fi
    case "$line" in
      OK) SIGN_INS[$key]="" ;;
      "") SIGN_INS[$key]="sign-in preflight: the $2 profile on $1 could not be checked (the device or its fixtures did not answer)" ;;
      *) SIGN_INS[$key]=$line ;;
    esac
    [ -z "${SIGN_INS[$key]}" ] || echo "${SIGN_INS[$key]}" >&2
  fi
  SIGNIN_DETAIL=${SIGN_INS[$key]}
}

names_device() { # names_device DEVICE: the selection has a row on it (a whole run, or a whole group, has)
  local selected=$ONLY_IDS other
  if [ -n "$ONLY_CHECK" ]; then
    [[ "$ONLY_CHECK" == *:* ]] || return 0
    selected="|$ONLY_CHECK|"
  elif [ -z "$ONLY_LIST" ]; then
    return 0
  fi
  # exact ids and SOURCE-TARGET pairs: target names hold '-' themselves (linux, linux-peer)
  [[ "$selected" != *":$1|"* ]] || return 0
  for other in "${TLIST[@]}"; do
    [[ "$selected" != *":$1-$other|"* && "$selected" != *":$other-$1|"* ]] || return 0
  done
  return 1
}

signin_preflight() {
  local row id need group device problems rows=()
  if ! skipped team-lifecycle || ! skipped team-roles; then
    team_check_devices
    for group in team-lifecycle team-roles; do
      skipped "$group" && continue
      for device in "${TEAM_DEVICES[@]}"; do # owner and member: the device's own account and its second profile
        skipped "$group:$device" || rows+=("$group:$device|$device/default $device/teammate")
      done
    done
  fi
  if ! skipped inbox-approval; then
    for device in "${TLIST[@]}"; do # the teammate's device sends to this one
      skipped "inbox-approval:$device" || rows+=("inbox-approval:$device|$device/default $TEAMMATE/default")
    done
  fi
  # Every target's own sign-in carries its other rows: they run, and this row says why they fail.
  for device in "${TLIST[@]}"; do
    names_device "$device" || continue
    signin_probe "$device" default
    [ -z "$SIGNIN_DETAIL" ] || record "sign-in:$device" FAIL 0 "$SIGNIN_DETAIL"
  done
  for row in "${rows[@]}"; do
    id=${row%%|*} problems=""
    for need in ${row#*|}; do
      signin_probe "${need%/*}" "${need##*/}"
      [ -z "$SIGNIN_DETAIL" ] || problems+="${problems:+ ; }$SIGNIN_DETAIL"
    done
    [ -n "$problems" ] || continue
    record "$id" FAIL 0 "$problems"
    BLOCKED_ROWS+="$id|"
  done
}

test_device_application() {
  local group=$1 script=$2 base_flags=${3:-} flags
  skipped "$group" && return
  shift 3 2>/dev/null || shift $#
  local devices=("$@") device id out status t0
  [ ${#devices[@]} -gt 0 ] || devices=("${TLIST[@]}")
  for device in "${devices[@]}"; do
    flags=$base_flags
    id="$group:$device"
    skipped "$id" && continue
    t0=$(now)
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage the device fixture"
      continue
    fi
    case "$group" in
      team-lifecycle|team-roles)
        flags+=" --team $SMOKE_TEAM"
        [ "$device" != "$TEAMMATE" ] || flags+=" --device-role member" ;;
      doctor-lifecycle|session-limit) flags=$device ;;
    esac
    out=$(device_py "$device" "$script" $flags 2>&1); status=$?
    if [ "$status" = 0 ] && python3 -c '
import json,sys
r=json.loads(sys.argv[1])
assert r["check"]==sys.argv[2] and r["status"]=="PASS"
assert r.get("enrollment_preserved") or sys.argv[2] in ("doctor-lifecycle", "session-limit")
if sys.argv[2] in ("team-lifecycle", "team-roles"):
 assert all(r[k] for k in ("create_get_list_delete", "invite_accept_decline_cancel", "independent_verified_recipient"))
 assert sys.argv[2]!="team-roles" or r["roles_remove_leave_transfer"]
elif sys.argv[2]=="doctor-lifecycle":
 assert all(r[k] for k in ("healthy_requires_terminal_and_exec", "failure_explained", "repair_recovers"))
elif sys.argv[2]=="session-limit":
 assert r["opened"]==25 and r["closed_not_counted"] and r["reopened_after_close"]==5
elif sys.argv[2]=="tunnel-transfer":
 assert r["upload_16mib"] and r["download_16mib"]
elif sys.argv[2]=="tunnel-address":
 assert all(r[k] for k in ("new_serves_marker", "old_stops_serving", "console_shows_new_address"))
elif sys.argv[2]=="tunnel-survival":
 assert all(r[k] for k in ("pause_resume", "daemon_restart", "update", "host_service_restart"))
elif sys.argv[2]=="preview-survival":
 assert all(r[k] for k in ("daemon_restart", "origin_unavailable", "origin_recovers", "stop_ends")) and r["host_restart"] in ("survived", "not_run")
elif sys.argv[2]=="tunnel-failures":
 assert r["origin_stopped"] and r["host_stopped"]
elif sys.argv[2]=="network-inventory":
 assert r["edges_and_verified_relays"]
elif sys.argv[2]=="tunnel-lifecycle":
 assert all(r[k] for k in ("status_doctor_logs", "capture_replay", "pause_resume", "port_policy"))
elif sys.argv[2]=="config-sync":
 assert all(r[k] for k in ("repository_connect_list", "validate_apply", "status_assignment", "force_pull", "unassign"))
elif sys.argv[2]=="config-survival":
 assert all(r[k] for k in ("config_set_survives_update", "customization_survives_update", "reset_restores"))
elif sys.argv[2]=="approve-refusals":
 assert r["refusals"] == ["machine_not_found", "approval_not_pending"]
elif sys.argv[2]=="tunnel-manage":
 assert all(r[k] for k in ("create_show_list_delete", "route_add_update_remove", "rename"))
elif sys.argv[2]=="tunnel-public-protocols":
 assert r["public_tcp_echo"] and r["tls_passthrough_origin_certificate"]
else:
 raise AssertionError("unknown device application")
' "$out" "$group" 2>/dev/null; then
      record "$id" PASS $(( $(now)-t0 ))
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$out"
    fi
  done
}

# The origin stays on its enrolled device; TLS/ALPN/body/WebSocket probes run
# here, independently of that device's network and client credentials.
test_preview_protocols() {
  local kind=${1:-preview} flag=""
  [ "$kind" = tunnel ] && flag=" --tunnel"
  skipped $kind-protocols && return
  local probe_root probe device id tag phase url marker output parent status success command t0
  probe_root=$(mktemp -d)
  probe="$probe_root/protocol-client"
  # preview-protocol-client beside this script: built elsewhere for hosts that must not compile
  if ! { cp "$HERE/preview-protocol-client" "$probe" 2>/dev/null ||
      (cd "$HERE/../.." && GOMAXPROCS=2 GOFLAGS=-p=2 go build -o "$probe" "$HERE/preview_protocol_client.go"); } >"$probe_root/build.log" 2>&1; then
    for device in "${TLIST[@]}"; do record_command_failure "preview-protocols:$device" 0 "$(cat "$probe_root/build.log")"; done
    rm -rf "$probe_root"
    return
  fi
  for device in "${TLIST[@]}"; do
    id="$kind-protocols:$device"
    skipped "$id" && continue
    t0=$(now); tag="$kind-protocols-$device"; success=0; output=""
    if ! stage_terminal_fixtures "$device"; then
      record "$id" FAIL 0 "could not stage compressed protocol fixture"
      continue
    fi
    printf '%s\n' "python3 /tmp/$RUN_ID/preview_protocols.py $device$flag && echo PREVIEW_PROTOCOLS_OK" | device_job "$device" "$tag"
    phase=$(ctl "$device" "python3 /tmp/$RUN_ID/session_controller.py wait --job /tmp/$RUN_ID/$tag --expected-state preview_protocol_required" 2>&1); status=$?
    output="$phase"
    if [ "$status" = 0 ]; then
      url=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["url"])' "$phase")
      marker=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["marker"])' "$phase")
      output=$("$probe" --url "$url" --marker "$marker" 2>&1); status=$?
      if [ "$status" = 0 ]; then success=1; fi
      command=$(python3 "$HERE/session_controller.py" signal --phase "$phase" --success "$success" --expected-state preview_protocol_required)
      ctl "$device" "$command" >/dev/null 2>&1 || success=0
    fi
    parent=$(ctl "$device" "python3 /tmp/$RUN_ID/session_controller.py finish --job /tmp/$RUN_ID/$tag" 2>&1); status=$?
    if [ "$success" = 1 ] && command_ok "$status" "$parent" && marker_present "$parent" PREVIEW_PROTOCOLS_OK; then
      record "$id" PASS $(( $(now)-t0 )) "HTTP1/2/3, WebSocket binary/Unicode,16MiB body; exact cleanup"
    else
      record_command_failure "$id" $(( $(now)-t0 )) "$output
$parent"
    fi
  done
  rm -rf "$probe_root"
}

# fixture_check ID: the console-* rows (console_rows.py), billing-console, bandwidth-throttle-send, plus-alias-signup (billing_checks.py), free-plan, config-team-default, team-business, recording-key-rotation (PB-R1: C307, C308, F25-11, F25-12; fixture_checks.py:
# their own throwaway machines on SMOKE_FIXTURE_HOST as the Free fixture account, the smoke team's owner or new throwaway accounts;
# preflight_fixtures.py verified the fixtures).
fixture_check() {
  skipped "$1" && return
  local t0 out status detail
  t0=$(now); out=$(python3 "$HERE/fixture_checks.py" "$1" 2>&1); status=$?
  detail=$(python3 -c 'import json,sys;r=json.loads(sys.argv[1].strip().splitlines()[-1]);print(r["status"]+" "+r["detail"])' "$out" 2>/dev/null) || detail="FAIL no receipt: $(tr '\n' ' ' <<<"${out: -200}")"
  if [ "$status" = 0 ] && [ "${detail%% *}" = PASS ]; then record "$1" PASS $(( $(now)-t0 )) "${detail#PASS }"
  else record "$1" FAIL $(( $(now)-t0 )) "${detail#FAIL }"; fi
}

# recipe_checks_run: PLAN F26 (CHECKLIST F26-01..08, X-47) through recipe_checks.py, one run (one throwaway account and
# creator container on SMOKE_FIXTURE_HOST) that prints a receipt line per row. A real Linux, macOS or Windows row needs a clean
# throwaway machine (SMOKE_RECIPE_<OS>_SSH, no Paperboat on it); without one it is NOT RUN.
RECIPE_CHECKS="recipe-lifecycle recipe-errors recipe-vaults recipe-api-tokens recipe-lifetimes recipe-install:container recipe-apply:container"
RECIPE_MACHINE_CHECKS="recipe-install:linux recipe-install:macos recipe-install:windows recipe-apply:windows"
# account_rows.py (same harness, an account of its own: a vault reset replaces the account's ENV keys): F10-07
# env-vault-reset-locked, F27-05 held-web-ports, F1-03 pair-token-refusals (waits out a token's 10 minute lifetime).
ACCOUNT_CHECKS="env-vault-reset-locked:container held-web-ports:container"
ACCOUNT_MACHINE_CHECKS="env-vault-reset-locked:windows env-vault-reset-locked:macos pair-token-refusals:linux held-web-ports:macos held-web-ports:windows pair-token-refusals:macos pair-token-refusals:windows"
harness_checks_run() { # harness_checks_run SCRIPT CONTAINER_IDS REAL_MACHINE_IDS
  local script=$1 id os setting out line status secs detail ids=()
  for id in $2; do skipped "$id" || ids+=("$id"); done
  for id in $3; do
    skipped "$id" && continue
    os=${id#*:}; setting=SMOKE_RECIPE_${os^^}_SSH
    if [ -n "${!setting:-}" ]; then ids+=("$id"); else record "$id" "NOT RUN" 0 "no clean $os machine in this run ($setting)"; fi
  done
  [ ${#ids[@]} -gt 0 ] || return 0
  out=$(python3 "$HERE/$script" "$(IFS=,; echo "${ids[*]}")" --expect-version "$EXPECT_VERSION")
  for id in "${ids[@]}"; do
    line=$(python3 -c 'import json,sys
for text in sys.argv[1].splitlines():
    try: row = json.loads(text)
    except ValueError: continue
    if isinstance(row, dict) and row.get("check") == sys.argv[2]:
        print(row["status"], row["seconds"], " ".join(str(row["detail"]).split())); break' "$out" "$id")
    read -r status secs detail <<<"$line"
    if [ "$status" = PASS ]; then record "$id" PASS "$secs" "$detail"
    else record "$id" FAIL "${secs:-0}" "${detail:-no receipt from $script}"; fi
  done
}
# Browser rows (browser_links.py, CHECKLIST F9-10): real Chromium and WebKit, which meet the Free plan sign-in gate that
# curl and scripts never do. One run of a throwaway Free account's tunnel and preview through every edge serves all five.
BROWSER_LINK_CHECKS="browser-tunnel-signed-out browser-tunnel-owner browser-preview-signed-out browser-preview-owner browser-console-status"
browser_links_run() { harness_checks_run browser_links.py "$BROWSER_LINK_CHECKS" ""; }
recipe_checks_run() { harness_checks_run recipe_checks.py "$RECIPE_CHECKS" "$RECIPE_MACHINE_CHECKS"; }
account_rows_run() { harness_checks_run account_rows.py "$ACCOUNT_CHECKS" "$ACCOUNT_MACHINE_CHECKS"; }

# Console page rows (console_pages.py, README.md "Console page rows"): every signed-in console page and feature, run
# through fixture_check. The browser is SMOKE_PW_MODULE (console_browser.sh puts it on another host).
CONSOLE_PAGE_CHECKS="console-public console-account console-account-delete console-previews console-tunnels console-files console-team console-env console-config-sync console-terminal console-terminal-fleet console-site console-access-login console-announcements admin-panel"

# ---------------------------------------------------------------- run
# Preflight: every operator fixture of the checks about to run exists, or nothing starts (preflight_fixtures.py names what is missing).
fixture_ids=$(for id in config-team-default free-plan team-business recording-key-rotation console-team-admin console-signout-switch console-invite-mail console-recording-replay billing-console bandwidth-throttle-send plus-alias-signup billing-team-lifecycle policy-capabilities policy-cli policy-token machine-tags policy-team tunnel-create tunnel-route-rules tunnel-ip-rules preview-ip-rules tunnel-origin tunnel-origin-proxies billing-renewal-failure billing-team-yearly billing-usage-categories billing-sandbox-purchase billing-declined-card billing-topup staging-edge-outage staging-edge-idle $CONSOLE_PAGE_CHECKS $RECIPE_CHECKS $RECIPE_MACHINE_CHECKS $ACCOUNT_CHECKS $ACCOUNT_MACHINE_CHECKS $BROWSER_LINK_CHECKS; do skipped "$id" || printf '%s,' "$id"; done)
[ -z "$fixture_ids" ] || python3 "$HERE/preflight_fixtures.py" --checks "${fixture_ids%,}" || exit 2
IFS=, read -r -a TLIST <<<"$TARGETS"
echo "Paperboat device smoke  run=$RUN_ID  expect=$EXPECT_VERSION  targets=$TARGETS"
printf '%-28s %-5s %7s  %s\n' TEST RESULT TIME DETAIL
signin_preflight

for d in "${TLIST[@]}"; do check_device "$d"; done
# windows-lifecycle: service stop/start/restart, crash recovery, keep-awake, exec (windows_lifecycle.py). The
# destructive reset-pair and uninstall checks run by hand: windows_lifecycle.py ... reset-pair uninstall.
if [[ ",$TARGETS," == *,"${WINDOWS_TARGET}",* ]] && ! skipped windows-lifecycle; then
  t0=$(now); out=$(python3 "$HERE/windows_lifecycle.py" --expect-version "$EXPECT_VERSION" --windows-install-json "$WINDOWS_INSTALL_JSON" \
    service crash availability exec 2>&1); status=$?
  if [ "$status" = 0 ]; then record "windows-lifecycle:$WINDOWS_TARGET" PASS $(( $(now)-t0 ))
  else record_command_failure "windows-lifecycle:$WINDOWS_TARGET" $(( $(now)-t0 )) "$out"; fi
fi

# Long-running work starts first so it overlaps the short checks.
for t in "${TLIST[@]}"; do
  skipped exec-long || start_long_exec "$t" "long-exec-$t" "$LONG_EXEC"
  skipped ssh-long || start_long_ssh "$t" "long-ssh-$t" "$LONG_SSH"
done

for t in "${TLIST[@]}"; do
  skipped exec || test_exec "$t"
  skipped terminal || test_terminal "$t"
  skipped ssh || test_ssh_short "$t"
  skipped transfer || test_transfer "$t"
done
for d in "${TLIST[@]}"; do
  [ "$d" = "$WINDOWS_TARGET" ] && continue
  skipped preview || test_preview "$d"
done
test_terminal_commands
test_terminal_features
skipped terminal-main || test_terminal_main_pairs
skipped terminal-drop || test_terminal_drop_pairs
skipped terminal-replay || test_terminal_replay
test_application_pairs exec-main exec_lifecycle.py exec
test_application_pairs ssh-main ssh_lifecycle.py
test_application_pairs ssh-tools ssh_tools_lifecycle.py
test_application_pairs transfer-multi transfer_lifecycle.py
test_application_pairs transfer-resume transfer_resume.py
# Open product bug: on Mac and Windows sources the own-daemon-restart answer takes over 5 s (red until fixed; newchecks/MAC-XYZ.md, WIN-REPRUN.md).
test_application_pairs exec-ssh-after-restart exec_ssh_after_restart.py  # restarts the source's daemon
test_application_pairs ssh-port-change ssh_port_change.py
test_application_pairs transfer-large transfer_large.py
test_application_pairs transfer-errors transfer_errors.py
test_application_pairs exec-repeat exec_lifecycle.py repeated
test_application_pairs readiness-main exec_lifecycle.py readiness
test_application_pairs exec-cancel exec_cancel.py
test_application_pairs ssh-doctor ssh_doctor_lifecycle.py
test_application_pairs ssh-alias ssh_alias_lifecycle.py
test_application_pairs inventory-freshness inventory_freshness.py
test_application_pairs inbox-manage inbox_manage.py
test_inbox_approval
test_private_access
test_fresh_pair_access
test_fresh_token_ssh_tools
test_uninstall_fresh uninstall-fresh
test_uninstall_fresh uninstall-foreign-files --foreign
test_application_pairs transfer-manage transfer_manage.py
test_application_pairs preview-manage preview_manage.py
test_application_pairs preview-inspect preview_inspect.py
test_application_pairs send-self send_self.py
test_application_pairs preview-access preview_access.py
test_application_pairs port-names port_names.py
test_team_checks
test_device_application tunnel-manage tunnel_manage.py
test_device_application tunnel-public-protocols tunnel_public_protocols.py
test_device_application approve-refusals approve_refusals.py
test_tunnel_domain
test_carrier_throughput
test_device_application config-sync config_sync.py
test_device_application tunnel-lifecycle tunnel_lifecycle.py
test_device_application tunnel-survival tunnel_survival.py
test_device_application tunnel-failures tunnel_failures.py
test_device_application tunnel-transfer tunnel_transfer.py
test_device_application tunnel-address tunnel_address.py
test_local_access_settings
test_device_application doctor-lifecycle doctor_lifecycle.py
test_device_application session-limit session_limit.py
test_device_application network-inventory network_inventory.py
test_preview_protocols
test_preview_protocols tunnel
for t in "${TLIST[@]}"; do
  skipped ssh-long || collect "ssh-long:$t" "long-ssh-$t" SSHFINAL "$LONG_SSH"
  skipped exec-long || collect "exec-long:$t" "long-exec-$t" FINAL "$LONG_EXEC"
done
# Restart/update checks interrupt live connections by design, so they run after the long holds finish.
test_device_application config-survival config_survival.py
test_device_application preview-survival preview_survival.py
# Drain moves machines between edges and cuts their live connections by design: after the long holds and the survival checks.
test_region_drain
test_forward_live
# reset-lifecycle re-pairs the target, which correctly drops its in-flight sessions: only after the long ssh/exec
# holds are collected, and after the relay/edge checks above, which need a synced pair, not a fresh one.
test_reset_lifecycle

if [ -n "$UPDATE_DIR" ]; then
  for t in "${TLIST[@]}"; do update_target "$t"; done
fi
test_update_crossbuild
test_env_scopes
fixture_check free-plan
fixture_check config-team-default
fixture_check team-business
fixture_check recording-key-rotation
# Console browser rows (console_rows.py), one headless browser at a time: F19-13, F2-07, F12-02-mail-live, F25-05.
fixture_check console-team-admin
fixture_check console-signout-switch
fixture_check console-invite-mail
fixture_check console-recording-replay
for id in $CONSOLE_PAGE_CHECKS; do fixture_check "$id"; done
browser_links_run
recipe_checks_run
account_rows_run
fixture_check billing-console
fixture_check bandwidth-throttle-send
fixture_check plus-alias-signup
fixture_check billing-team-lifecycle
fixture_check billing-renewal-failure
fixture_check billing-team-yearly
fixture_check billing-usage-categories
fixture_check billing-sandbox-purchase
fixture_check billing-declined-card
fixture_check billing-topup
# access_checks.py: F18 policy and API tokens, then F7-09 and F8 tunnel and preview rows, each on throwaway accounts and containers.
fixture_check policy-capabilities
fixture_check policy-cli
fixture_check policy-token
fixture_check machine-tags
fixture_check policy-team
fixture_check tunnel-create
fixture_check tunnel-route-rules
fixture_check tunnel-ip-rules
fixture_check preview-ip-rules
fixture_check tunnel-origin
fixture_check tunnel-origin-proxies
# F21-17, STAGING only (staging_edge_outage.py refuses anything else): the edges are cut off the staging control server.
fixture_check staging-edge-outage
# F21-37, STAGING only (staging_edge_idle.py): idle public TCP, TLS-passthrough and private streams. Refused unless every ready
# staging edge was started with a 120 s idle limit (README.md "Staging edge idle limit").
fixture_check staging-edge-idle
test_update_scheduled
test_update_window
test_update_fresh_install
test_update_floor

# ---------------------------------------------------------------- report
# A row that failed in an earlier receipt of this build and passes now counts as FAIL until its cause is recorded in
# SMOKE_RERUN_CAUSES (rerun_rule.py). The RERUN lines are not result rows: the row's own line stays as it ran.
apply_rerun_rule() {
  local verdicts id state label i status secs detail code
  if ! verdicts=$(for i in "${ROWS[@]}"; do IFS='|' read -r id status secs detail code <<<"$i"; [ "$status" != PASS ] || echo "$id"; done |
      python3 "$HERE/rerun_rule.py" --results-dir "$RESULTS_DIR" --version "$EXPECT_VERSION" --run "${SMOKE_RUN_ID:-$RUN_ID}" --causes "${SMOKE_RERUN_CAUSES:-}"); then
    echo "RERUN the rerun rule could not be applied (see above): this run does not pass" >&2
    FAILED=1
    return
  fi
  while IFS=$'\t' read -r id state label; do
    [ -n "$id" ] || continue
    for i in "${!ROWS[@]}"; do
      [ "${ROWS[$i]%%|*}" = "$id" ] || continue
      IFS='|' read -r _ status secs detail code <<<"${ROWS[$i]}"
      [ "$status" = PASS ] || continue
      ROWS[$i]="$id|$state|$secs|${label//|//}|$code"
    done
    [ "$state" = PASS ] || FAILED=1
    echo "RERUN $id: $label"
  done <<<"$verdicts"
}

if [ -n "$ONLY_CHECK" ]; then
  found=0
  for row in "${ROWS[@]}"; do [ "${row%%|*}" != "$ONLY_CHECK" ] || found=1; done
  if [ "$found" = 0 ]; then
    record "$ONLY_CHECK" FAIL 0 "requested check did not run; a retired check needs its original runner"
  fi
fi
if [ -n "$ONLY_LIST" ]; then
  for listed in ${ONLY_IDS//|/ }; do
    found=0
    for row in "${ROWS[@]}"; do [ "${row%%|*}" != "$listed" ] || found=1; done
    [ "$found" = 1 ] || record "$listed" FAIL 0 "listed green check did not run; fix the runner or the list"
  done
fi
for source in "${TLIST[@]}"; do ctl "$source" "rm -rf /tmp/$RUN_ID" >/dev/null 2>&1; done
apply_rerun_rule
{
  printf '{"run":"%s","at":"%s","expect_version":"%s","update_version":"%s","results":[' "$RUN_ID" "$STAMP" "$EXPECT_VERSION" "$UPDATE_VERSION"
  first=1
  for row in "${ROWS[@]}"; do
    IFS='|' read -r id status secs detail failure_code <<<"$row"
    [ $first = 1 ] || printf ','
    first=0
    printf '{"id":"%s","status":"%s","seconds":"%s","detail":%s' "$id" "$status" "$secs" "$(python3 -c 'import json,sys; print(json.dumps(sys.argv[1]))' "$detail")"
    [ "$failure_code" != network_dns ] || printf ',"triage":"NETWORK","failure_code":"network_dns"'
    printf '}'
  done
  printf ']}\n'
} > "$RESULTS_DIR/$STAMP.json"
echo
pass=$(printf '%s\n' "${ROWS[@]}" | grep -c '|PASS|'); fail=$(printf '%s\n' "${ROWS[@]}" | grep -c '|FAIL|')
notrun=$(printf '%s\n' "${ROWS[@]}" | grep -c '|NOT RUN|')
echo "PASS $pass  FAIL $fail  NOT RUN $notrun   results: $RESULTS_DIR/$STAMP.json"
if [ "$FAILED" != 0 ]; then
  python3 "$HERE/last_green.py" "$RESULTS_DIR/$STAMP.json" || \
    echo "Last-green report unavailable; smoke failures still block the gate." >&2
fi
exit $FAILED
