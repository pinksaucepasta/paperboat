# Sourced by remote-test.sh, win-remote-test.sh and nightly.sh. Where a shared runner board tool exists (PB_RUNNER,
# default ~/bin/runner), a test run needs the caller's own lock on the host (`runner take`) and refuses any other host the
# board knows. With board_may_take=1 (the pre-push check, which picks a free host itself) a free one is locked for the
# run. No tool: no-op.
board_tool=${PB_RUNNER:-$HOME/bin/runner}
board_name='' board_renew=''

board_guard() { # PURPOSE HOST... : the spellings of one host (alias, ssh destination); the first the board knows counts
  [ -x "$board_tool" ] || return 0
  local purpose=$1 name state=none
  shift
  for name in "$@"; do
    name=${name#*@}
    state=$("$board_tool" guard "$name" "$purpose" $$) || exit $?
    [ "$state" = none ] || break
  done
  [ "$state" != none ] || return 0
  if [ "$state" = taken ] && [ "${board_may_take:-}" != 1 ]; then # nobody held it, so this caller did not either
    "$board_tool" unguard "$name" $$ >/dev/null 2>&1 || true
    echo "$name: not run: you do not hold it. Take a host first (runner take POOL MINUTES \"owner: purpose\") and run on the one it prints." >&2
    exit 3
  fi
  board_name=$name
  # Redirected fully: the child must not hold the caller's pipes or lock descriptors open. It takes its sleep with it.
  ( trap 'kill "$!" 2>/dev/null; exit 0' TERM
    while kill -0 $$; do sleep 600 & wait "$!"; "$board_tool" keep "$name"; done ) </dev/null >/dev/null 2>&1 8>&- &
  board_renew=$!
}

board_release() {
  [ -z "$board_renew" ] || kill "$board_renew" 2>/dev/null || true
  [ -z "$board_name" ] || "$board_tool" unguard "$board_name" $$ >/dev/null 2>&1 || true
  board_renew='' board_name=''
}
