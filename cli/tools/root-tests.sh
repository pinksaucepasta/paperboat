#!/bin/sh
# Runs the cli tests that skip unless they run as root (service units, protected install state, the runtime
# command, the local daemon's privileged paths, the updater, the machine guard, session ownership and the
# system credential), under sudo. CI calls this,
# so a root-only failure is never hidden by a skip. Extra arguments go to go test (for example -run X).
#   cli/tools/root-tests.sh [go test args]
# Machine guard state the run creates (units, state, nft table, CA trust files) is removed afterwards, on
# success, failure and interruption, so a later `pb install` on the same host starts clean. A host with paperboatd (which
# runs the machine guard) already installed is refused: the tests would share its trust path.
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root/cli"
wrapper=$root/tools/ci/testwrapper.py
packages="./internal/hostruntime/service ./internal/hostruntime/hostinstall ./internal/hostruntimecmd ./internal/localdaemon ./internal/hostruntime/statedir ./internal/localapi
  ./internal/hostruntime/releaseeligibility ./internal/hostruntime/sessionowner
  ./internal/hostruntime/environmentkey ./internal/machineguard ./internal/privatetunnelproxy ./internal/machineservices ./cmd/pb ./internal/hostruntime/runtime
  ./internal/hostruntime/rootupdate ./internal/hostruntime/privateproxyconfig"
# The two-OS-user gateway checks run processes under these uids; they need no account.
# Root gets its own home, build cache and module cache, so nothing of the caller's ever becomes root's (a root-owned file
# there fails every later build with "permission denied"). Its module cache fills from the caller's downloads, read only,
# before the usual proxy.
# The repository's Go: the machine's may be older.
gobin=$("$root/tools/dev/go-ensure.sh") || exit 1
export PATH=$gobin:$PATH GOTOOLCHAIN=local

guard_paths="/etc/systemd/system/paperboatd.service
  /var/lib/paperboat-machineguard /run/paperboat-machineguard /usr/local/libexec/paperboat-machineguard"
trust_glob=/usr/local/share/ca-certificates/paperboat-machineguard-
for path in $guard_paths; do
  if sudo test -e "$path"; then
    echo "cli-root-tests: $path exists; run on a host without Paperboat's service or machine guard state (pb uninstall first)" >&2
    exit 1
  fi
done
# Install state the hostinstall tests create when the host had none is removed too.
install_created=""
for path in /usr/local/libexec/paperboat /var/lib/paperboat-installer; do
  if ! sudo test -e "$path"; then install_created="$install_created $path"; fi
done
trust_before=$(sudo sh -c "ls -1 ${trust_glob}*.crt 2>/dev/null" || true)

# A root test can leave /tmp's mode changed or root-owned files in the cli tree; cleanup puts both back, so the
# caller's later non-root steps still build ("mkdir /tmp/go-build…: permission denied"). Temp dirs stay the
# defaults: a longer TMPDIR/GOTMPDIR pushes unix socket paths past the limit (go test also hands GOTMPDIR to tests).
caller="$(id -u):$(id -g)"
clidir=$(pwd)

cleanup() {
  status=$?
  set +e
  sudo chmod 1777 /tmp
  sudo chown -R "$caller" "$clidir" 2>/dev/null
  sudo rm -rf /tmp/pb-root-gocache /tmp/pb-root-gopath # root's own build and module caches: a second copy of the cli build, never read again
  if [ "$(uname -s)" = Linux ]; then
    sudo systemctl disable --now paperboatd.service 2>/dev/null
    sudo rm -rf $guard_paths $install_created
    sudo systemctl daemon-reload 2>/dev/null
    sudo nft delete table inet paperboat_machineguard 2>/dev/null
    changed=0
    for file in $(sudo sh -c "ls -1 ${trust_glob}*.crt 2>/dev/null" || true); do
      case "
$trust_before
" in *"
$file
"*) ;; *) sudo rm -f "$file"; changed=1 ;; esac
    done
    if [ "$changed" = 1 ]; then sudo update-ca-certificates --fresh >/dev/null 2>&1; fi
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT TERM

userdownloads=$(go env GOMODCACHE)/cache/download
proxy=$(go env GOPROXY)
# On Linux the open browser test needs a desktop session, which tools/ci/job.sh cli_extras gives it in a step of its own.
on_github=; [ "$(uname -s)" != Darwin ] || on_github=${GITHUB_ACTIONS:-}
sudo -H env "PATH=$PATH" GOTOOLCHAIN=local GOCACHE=/tmp/pb-root-gocache GOPATH=/tmp/pb-root-gopath \
  GOMODCACHE=/tmp/pb-root-gopath/pkg/mod GOPROXY="file://$userdownloads,$proxy" GOFLAGS=-modcacherw \
  PB_TWO_USER_UIDS=64001,64002 CI="${CI:-}" GITHUB_ACTIONS="$on_github" \
  python3 "$wrapper" ${PB_TESTWRAPPER_SAVE:+--save "$PB_TESTWRAPPER_SAVE"} go test -count=1 -timeout 30m "$@" $packages
