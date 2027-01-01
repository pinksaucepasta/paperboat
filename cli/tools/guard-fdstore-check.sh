#!/bin/sh
# Does a daemon-reload after paperboatd's unit file is gone still leave systemd (PID 1) standing?
# systemd 255.4 (Ubuntu 24.04) aborts PID 1 when a unit with stored descriptors has no unit file (systemd #35288):
# the machine guard runs inside paperboatd.service and keeps one socket per lease in the unit's descriptor store
# (FileDescriptorStoreMax), and three paths delete the unit file and reload. Each runs ITER times in a systemd
# container with the real paperboatd holding LEASES stored sockets; the check fails when the container's init dies.
# One container per path, recreated after a crash.
#   rollback   a fresh `pb install` made to fail after paperboatd started (systemctl shim): its rollback
#   uninstall  `pb uninstall`
#   purge      `pb __runtime-service uninstall` (the root step of the uninstall, run directly)
# usage: cli/tools/guard-fdstore-check.sh <pb-linux-binary> <holder.test> [rollback|uninstall|purge|all] [ITER=25] [LEASES=17]
#   holder.test: (cd cli && go test -c -o holder.test ./internal/machineguard) for the same arch as the container.
# The container's user pbt (uid 1000, sudo) is the login user. Needs docker (sudo -n); the image is
# server/ee/e2e/multi/machine.Dockerfile. Exit 0: init survived every round.
set -u
pb=$1 holder=$2 which=${3:-all} iter=${4:-25} leases=${5:-17}
root=$(cd "$(dirname "$0")/../.." && pwd)
D="sudo -n docker"
$D image inspect paperboat-e2e-machine >/dev/null 2>&1 || $D build -q -t paperboat-e2e-machine - <"$root/server/ee/e2e/multi/machine.Dockerfile" >/dev/null || exit 2
domain=harness.example.test
logdir=$(mktemp -d "${TMPDIR:-/tmp}/guard-fdstore.XXXXXX") # kept when a round fails

collect() { # container path round: the container files, its journal and its output, before it is removed
	d=$logdir/$2-$3; mkdir -p "$d"
	$D cp "$1:/root/." "$d" >/dev/null 2>&1
	$D logs "$1" >"$d/container.log" 2>&1
	$D exec "$1" journalctl --no-pager >"$d/journal.log" 2>&1
}

start() { # name
	$D rm -f "$1" >/dev/null 2>&1
	$D run -d --name "$1" --memory 768m --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock paperboat-e2e-machine >/dev/null || return 1
	for _ in $(seq 40); do $D exec "$1" systemctl is-system-running --wait >/dev/null 2>&1 && break; sleep 2; done
	$D cp "$pb" "$1:/home/pbt/pb" && $D cp "$holder" "$1:/root/holder.test" && $D exec "$1" sh -c 'chown pbt /home/pbt/pb; chmod 755 /home/pbt/pb /root/holder.test'
	$D exec -i "$1" sh -c 'cat > /root/round.sh' <<'ROUND'
# one round as root: $1 path, $2 browser domain, $3 leases
set -u
path=$1 domain=$2 leases=$3 unit=paperboatd.service
as_pbt() { su -s /bin/sh pbt -c "$1"; }
rm -f /run/fdstore-ready /run/fdstore-injected /usr/local/sbin/systemctl
# The install's root step runs `systemctl` by name, first on sudo's secure_path: this shim fails the install after
# paperboatd started and holds its leases, so the install's own rollback (stop, remove the unit file, daemon-reload) runs.
cat > /tmp/systemctl.shim <<'SHIM'
#!/bin/sh
/usr/bin/systemctl "$@"; rc=$?
if [ "$rc" = 0 ] && [ "${1:-}" = restart ] && [ "${2:-}" = paperboatd.service ]; then
	for _ in $(seq 100); do [ -e /run/fdstore-ready ] && break; sleep 0.1; done
	/usr/bin/systemctl show paperboatd.service -p NFileDescriptorStore --value >/run/fdstore-count
	touch /run/fdstore-injected; exit 1 # the install fails after paperboatd started and holds its leases
fi
exit $rc
SHIM
hold() {
	PB_FDSTORE_HARNESS_LEASES=$leases PB_FDSTORE_HARNESS_READY=/run/fdstore-ready PB_FDSTORE_HARNESS_DOMAIN=$domain \
		/root/holder.test -test.run TestHoldLeasesForFDStoreHarness -test.timeout 5m >/root/holder.log 2>&1 &
	holder=$!
}
waitready() { for _ in $(seq 300); do [ -e /run/fdstore-ready ] && return 0; sleep 0.1; done; echo "paperboatd's guard never held its leases"; tail -n 5 /root/holder.log; return 1; }
case $path in
rollback)
	install -m 755 /tmp/systemctl.shim /usr/local/sbin/systemctl
	hold
	as_pbt '/home/pbt/pb install' >/root/op.log 2>&1 && { echo "injected install failure did not fail"; exit 3; }
	rm -f /usr/local/sbin/systemctl
	[ -e /run/fdstore-injected ] || { echo "install failed before paperboatd started:"; tail -n 5 /root/op.log; exit 3; }
	[ -e /run/fdstore-ready ] || { echo "paperboatd's guard never held its leases"; tail -n 5 /root/holder.log; exit 3; }
	[ "$(cat /run/fdstore-count)" -ge "$leases" ] || { echo "descriptor store held $(cat /run/fdstore-count), want $leases"; exit 3; }
	;;
uninstall|purge)
	as_pbt '/home/pbt/pb install' >/root/op.log 2>&1 || { echo "install:"; tail -n 5 /root/op.log; exit 3; }
	hold; waitready || exit 3
	stored=$(systemctl show $unit -p NFileDescriptorStore --value)
	[ "$stored" -ge "$leases" ] || { echo "descriptor store held $stored, want $leases"; exit 3; }
	if [ "$path" = uninstall ]; then as_pbt '/usr/local/bin/pb uninstall --yes' >/root/op.log 2>&1
	else /usr/local/bin/pb __runtime-service uninstall >/root/op.log 2>&1; fi
	;;
esac
kill $holder 2>/dev/null; wait $holder 2>/dev/null
exit 0
ROUND
}

alive() { # the container runs and its systemd answers
	[ "$($D inspect -f '{{.State.Running}}' "$1")" = true ] || return 1
	state=$(timeout 30 $D exec "$1" systemctl is-system-running 2>/dev/null); [ "$state" = running ] || [ "$state" = degraded ]
}

fail=0
for path in $([ "$which" = all ] && echo rollback uninstall purge || echo "$which"); do
	name=pb-fdstore-$path-$$
	start $name || { echo "$path: container did not start"; exit 2; }
	crashes=0 broken=0
	for i in $(seq "$iter"); do
		out=$($D exec $name sh /root/round.sh "$path" "$domain" "$leases" 2>&1); rc=$?
		if ! alive $name; then
			crashes=$((crashes + 1)); echo "$path round $i: init died (container exit $($D inspect -f '{{.State.ExitCode}}' $name)); logs in $logdir/$path-$i"
			collect $name $path $i
			start $name || exit 2
		elif [ $rc != 0 ]; then
			broken=$((broken + 1)); printf '%s\n' "$out" >"$logdir/$path-$i.out"; echo "$path round $i: harness step failed (rc=$rc), full output in $logdir/$path-$i.out: $(printf '%s' "$out" | tail -n 3)"
		fi
	done
	echo "$path: $iter rounds, init crashes=$crashes, harness failures=$broken"
	[ $crashes = 0 ] && [ $broken = 0 ] || fail=1
	[ $crashes = 0 ] && [ $broken = 0 ] || collect $name $path final
	$D rm -f $name >/dev/null
done
[ $fail = 0 ] && rm -rf "$logdir" || echo "failed rounds: logs kept in $logdir"
exit $fail
