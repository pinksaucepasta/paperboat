#!/bin/sh
# Run ON a disposable Linux host with INSTALL_LINE, an unused install line, in the environment (selfhost_rows.sh does): CHECKLIST S4-07,
# the pbh maintenance commands on a freshly added node. Wrong arguments are refused. Removes the node and its data on exit; remove it in
# the console or the admin panel too.
set -u
bad=0
trap 'sudo -n pbh uninstall --remove-data --confirm-remove-data >/dev/null 2>&1 || true' EXIT
sh -c "$INSTALL_LINE" >/dev/null 2>&1 || { echo 'FAIL the install line'; exit 1; }
unset INSTALL_LINE
cell() { # name expected-exit(zero|nonzero|nonzero-or-zero: a cloud firewall may keep ports closed) pattern command...
  name=$1 want=$2 pattern=$3; shift 3
  out=$(timeout 200 "$@" 2>&1); rc=$?
  if { [ "$want" = zero ] && [ $rc != 0 ]; } || { [ "$want" = nonzero ] && [ $rc = 0 ]; } || ! printf '%s\n' "$out" | grep -qE "$pattern"; then
    echo "FAIL $name: exit $rc (wanted $want, /$pattern/)"; printf '%s\n' "$out" | tail -6; bad=1
  else echo "ok   $name"; fi
}
cell check-host zero 'Supported self-host operating system' sudo -n pbh check-host
cell version zero '^pbh 20[0-9]{2}\.' pbh version
cell help zero 'check-host' pbh help
cell status zero 'Active: active' sudo -n pbh status
cell doctor nonzero-or-zero 'ok +host firewall' sudo -n pbh doctor
cell logs zero '.' sudo -n pbh logs --lines 5
cell restart zero 'Restarted paperboat-selfhost' sudo -n pbh restart
cell active-after-restart zero '^active$' systemctl is-active paperboat-selfhost.service
cell restart-relay zero '[Rr]estarted' sudo -n pbh restart relay
cell update zero 'already installed' sudo -n pbh update --yes
cell old-code-command nonzero 'unknown command' pbh selfhost code
cell logs-wrong-argument nonzero 'use pbh logs' sudo -n pbh logs nosuch
[ $bad = 0 ] && echo 'PASS pbh check-host, version, status, doctor, logs, restart and update on a node'
exit $bad
