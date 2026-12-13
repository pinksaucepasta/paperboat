#!/usr/bin/env bash
# A company network with a TLS-inspecting firewall on this Linux or macOS host: mitmproxy (upstream certificates
# verified, so a self-signed server is refused) is the only way out; its CA is trusted by the OS; the proxy is set the
# way a company sets it; direct TCP and all UDP but DNS to the system resolver are dropped. README.md beside this file.
#   sudo rig.sh up [env|pac]   env: HTTPS_PROXY/HTTP_PROXY + system proxy; pac: system PAC URL (Linux has no PAC: env)
#   sudo rig.sh verify | status | down | trust | untrust   trust/untrust: the mitmproxy CA in/out of the OS store
# example.com and downloads.mitmproxy.org below are deliberate: the rig's verify target and its pinned official download.
set -uo pipefail
VERSION=12.2.1
PORT=${PBRIG_PORT:-8899}
D=/opt/pbrig
CONF=$D/conf
LOG=$D/proxy.log
HERE=$(cd "$(dirname "$0")" && pwd)
OS=$(uname -s)
PROXY=http://127.0.0.1:$PORT
PAC=http://127.0.0.1:$PORT/proxy.pac
NOPROXY=localhost,127.0.0.1,::1
USER_=${SUDO_USER:-$(id -un)}
CA_LINUX=/usr/local/share/ca-certificates/pbrig-mitmproxy.crt
# The pool runner's own agent (GitHub) and its reverse ssh tunnel must keep working, or the host is lost.
GITHUB_HOSTS="github.com api.github.com pipelines.actions.githubusercontent.com broker.actions.githubusercontent.com
 results-receiver.actions.githubusercontent.com launch.actions.githubusercontent.com"

say() { echo "pbrig: $*"; }
die() { echo "pbrig: $*" >&2; exit 1; }
as_user() { sudo -u "$USER_" -H "$@"; }
mitm() { find $D/bin -name mitmdump -type f | head -1; }

install_mitm() {
  local arch
  case $OS-$(uname -m) in
    Linux-x86_64) arch=linux-x86_64 ;;
    Linux-aarch64) arch=linux-aarch64 ;;
    Darwin-arm64) arch=macos-arm64 ;;
    Darwin-x86_64) arch=macos-x86_64 ;;
    *) die "no mitmproxy build for $OS $(uname -m)" ;;
  esac
  mkdir -p $D/bin && chmod 755 $D
  curl -fsSL --retry 3 "https://downloads.mitmproxy.org/$VERSION/mitmproxy-$VERSION-$arch.tar.gz" | tar -xz -C $D/bin ||
    die "step install: mitmproxy $VERSION download failed"
  [ -n "$(mitm)" ] || die "step install: no mitmdump in the mitmproxy $VERSION archive"
}

start_mitm() {
  mkdir -p $CONF && : >$LOG && : >$D/mitmdump.out
  cp "$HERE/addon.py" $D/addon.py && chmod 755 $D && chmod 644 $D/addon.py
  chown -R nobody $CONF $LOG $D/mitmdump.out && chmod 700 $CONF # nobody: the only user the firewall lets out
  # the redirections cover the whole subshell: nothing may hold the caller's stdout (an ssh session) open
  (cd /tmp && exec nohup sudo -u nobody "$(mitm)" --mode "regular@$PORT" --set confdir=$CONF --set ssl_insecure=false \
    -s $D/addon.py --set pbrig_log=$LOG --set pbrig_proxy_port="$PORT") </dev/null >>$D/mitmdump.out 2>&1 &
  for _ in $(seq 60); do
    [ -s $CONF/mitmproxy-ca-cert.pem ] && curl -fs -m 2 -o /dev/null $PAC && return
    sleep 1
  done
  tail -20 $D/mitmdump.out >&2
  die "step start: mitmdump did not serve $PAC within 60 s"
}

# macOS asks a person before anything changes the admin trust settings, pb's own install included. A managed Mac
# has that pre-approved, so for as long as the rig is up the right is "allow" (the original is saved and put back).
trust_right() {
  case $1 in
    # do not weaken the right unless its original rule is saved: down could never put it back
    open) [ -s $D/authdb.plist ] && return 0 # already open (a re-trust): the saved rule is the original, keep it
      security authorizationdb read com.apple.trust-settings.admin >$D/authdb.plist 2>/dev/null &&
        [ -s $D/authdb.plist ] || die "step trust: could not save the trust-settings.admin rule; not weakening it"
      security authorizationdb write com.apple.trust-settings.admin allow >/dev/null 2>&1 ;;
    restore) [ -s $D/authdb.plist ] && security authorizationdb write com.apple.trust-settings.admin <$D/authdb.plist >/dev/null 2>&1 ;;
  esac
}

trust_ca() {
  if [ "$OS" = Linux ]; then
    cp $CONF/mitmproxy-ca-cert.pem $CA_LINUX && update-ca-certificates >/dev/null 2>&1
  else
    trust_right open
    perl -e 'alarm 60; exec @ARGV' security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain \
      $CONF/mitmproxy-ca-cert.pem
  fi || die "step trust: the mitmproxy CA was not added to the OS store"
}

# pb's install asks a person at the Mac's screen to trust its own root (a certificate dialog nobody can answer on a
# pool VM). Stand in for that person: approve every root pb puts in its trusted-ca directory, as `sudo security
# add-trusted-cert` does in the dialog's name.
trust_watch() {
  cat >$D/watch.sh <<'WATCH'
while :; do
  for pem in "/Library/Application Support/Paperboat/machineguard/trusted-ca/"*.pem; do
    [ -e "$pem" ] || continue
    if ! security verify-cert -p ssl -c "$pem" -k /Library/Keychains/System.keychain >/dev/null 2>&1; then
      echo "$(date -u +%T) trusting $(basename "$pem")"
      perl -e 'alarm 60; exec @ARGV' security add-trusted-cert -d -r trustRoot -p ssl -k /Library/Keychains/System.keychain "$pem" 2>&1
    fi
    if security verify-cert -p ssl -c "$pem" -k /Library/Keychains/System.keychain >/dev/null 2>&1; then
      pkill -f "/usr/bin/security add-trusted-cert.*$pem" 2>/dev/null || true
    fi
  done
  sleep 1
done
WATCH
  nohup bash $D/watch.sh </dev/null >>$D/trust-watch.log 2>&1 &
  echo $! >$D/trust-watch.pid
}

untrust_ca() {
  if [ "$OS" = Linux ]; then
    rm -f $CA_LINUX && update-ca-certificates --fresh >/dev/null 2>&1
  else # remove-trusted-cert and delete-certificate -t wait for a person; deleting the certificate drops its trust too
    while perl -e 'alarm 30; exec @ARGV' security delete-certificate -c mitmproxy /Library/Keychains/System.keychain >/dev/null 2>&1; do :; done
  fi
}

mac_services() { networksetup -listallnetworkservices | sed 1d | grep -v '^\*'; }

set_proxy() { # $1 = env|pac
  local mode=$1 s
  : >$D/env.sh
  if [ "$OS" = Linux ] || [ "$mode" = env ]; then
    for v in HTTPS_PROXY HTTP_PROXY https_proxy http_proxy; do echo "export $v=$PROXY" >>$D/env.sh; done
    printf 'export NO_PROXY=%s\nexport no_proxy=%s\n' $NOPROXY $NOPROXY >>$D/env.sh
  fi
  chmod 644 $D/env.sh
  local pairs
  pairs=$(sed 's/^export //' $D/env.sh)
  if [ "$OS" = Linux ]; then
    # /etc/environment may not exist: record that, so down deletes the file our append creates instead of restoring it
    if [ -f /etc/environment ]; then cp /etc/environment $D/environment.orig; else : >$D/environment.was-absent; fi
    echo "$pairs" >>/etc/environment # shells (pam_env)
    # shellcheck disable=SC2086 # one word per variable
    systemctl set-environment $pairs # every service started from now on, Paperboat's among them
    return
  fi
  for v in $pairs; do launchctl setenv "${v%%=*}" "${v#*=}"; done
  while IFS= read -r s; do
    if [ "$mode" = pac ]; then
      networksetup -setautoproxyurl "$s" $PAC && networksetup -setautoproxystate "$s" on
    else
      networksetup -setwebproxy "$s" 127.0.0.1 "$PORT" && networksetup -setsecurewebproxy "$s" 127.0.0.1 "$PORT"
      networksetup -setproxybypassdomains "$s" localhost 127.0.0.1 ::1
    fi
  done < <(mac_services)
}

unset_proxy() {
  local v s
  for v in HTTPS_PROXY HTTP_PROXY https_proxy http_proxy NO_PROXY no_proxy; do
    if [ "$OS" = Linux ]; then systemctl unset-environment $v; else launchctl unsetenv $v; fi
  done
  [ "$OS" = Linux ] && {
    if [ -f $D/environment.orig ]; then cp $D/environment.orig /etc/environment;
    elif [ -f $D/environment.was-absent ]; then rm -f /etc/environment; fi
    return; }
  while IFS= read -r s; do
    networksetup -setwebproxystate "$s" off; networksetup -setsecurewebproxystate "$s" off
    networksetup -setautoproxystate "$s" off; networksetup -setproxybypassdomains "$s" Empty
  done < <(mac_services)
}

resolvers() {
  if [ "$OS" = Linux ]; then
    awk '/^nameserver/{print $2}' /etc/resolv.conf /run/systemd/resolve/resolv.conf 2>/dev/null
  else
    scutil --dns | awk '/nameserver\[/{print $3}'
  fi | grep -v -e '^127\.' -e '^::1$' | sort -u
}

tunnel_peers() { # the remote ends of established ssh client connections: the pool's reverse tunnel
  if [ "$OS" = Linux ]; then ss -tnH state established '( dport = :22 )' | awk '{print $5}'
  else lsof -nP -iTCP:22 -sTCP:ESTABLISHED | awk 'NR>1{print $9}' | grep -- '->' | sed 's/.*->//'
  fi | sed 's/:22$//; s/^\[//; s/\]$//' | grep -v -e '^127\.' -e '^::1$' | sort -u
}

fw_up_linux() {
  local cgroups ipt r family
  cgroups=$(for p in $(pgrep -f 'Runner\.(Listener|Worker)'); do sed -n 's|^0::/||p' /proc/$p/cgroup; done |
    sort -u | grep -v -e '^user\.slice' -e paperboat)
  for ipt in iptables ip6tables; do
    $ipt -N PBRIG || die "step firewall: $ipt chain PBRIG exists (run down first)"
    $ipt -A PBRIG -o lo -j RETURN
    $ipt -A PBRIG -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN
    $ipt -A PBRIG -m owner --uid-owner nobody -j RETURN
    for r in $cgroups; do $ipt -A PBRIG -m cgroup --path "$r" -j RETURN; done
    family=4; [ $ipt = ip6tables ] && family=6
    for r in $(tunnel_peers); do [[ $r == *:* ]] && [ $family = 4 ] && continue; [[ $r != *:* ]] && [ $family = 6 ] && continue
      $ipt -A PBRIG -p tcp -d "$r" --dport 22 -j RETURN; done
    for r in $(resolvers); do [[ $r == *:* ]] && [ $family = 4 ] && continue; [[ $r != *:* ]] && [ $family = 6 ] && continue
      $ipt -A PBRIG -p udp -d "$r" --dport 53 -j RETURN; $ipt -A PBRIG -p tcp -d "$r" --dport 53 -j RETURN; done
    $ipt -A PBRIG -p udp -j DROP
    $ipt -A PBRIG -j DROP
    $ipt -I OUTPUT 1 -j PBRIG
  done
  say "firewall: exempt cgroups: ${cgroups:-none}"
}

fw_down_linux() {
  for ipt in iptables ip6tables; do
    while $ipt -D OUTPUT -j PBRIG 2>/dev/null; do :; done
    $ipt -F PBRIG 2>/dev/null; $ipt -X PBRIG 2>/dev/null
  done
}

fw_up_mac() {
  local keep h
  pfctl -s info 2>/dev/null | grep -q 'Status: Enabled' && echo enabled >$D/pf.was || echo disabled >$D/pf.was
  # what the runner has open now (its agent, the tunnel, the VM host), and GitHub's agent hosts as resolved now:
  # pf matches users, not programs, and the agent runs as the same user as the tests
  keep=$( { lsof -nP -iTCP -sTCP:ESTABLISHED | awk 'NR>1 && $1 !~ /^(pb|paperboat)/{print $9}' | grep -- '->' |
    sed 's/.*->//; s/:[0-9]*$//; s/^\[//; s/\]$//'
    for h in $GITHUB_HOSTS; do dscacheutil -q host -a name "$h" | awk '/^ip_address|^ipv6_address/{print $2}'; done
    route -n get default 2>/dev/null | awk '/gateway/{print $2}'; } | grep -v -e '^127\.' -e '^::1$' | sort -u)
  echo "$keep" >$D/keep.txt
  {
    echo "table <pbrig_keep> persist file \"$D/keep.txt\""
    echo "table <pbrig_dns> persist { $(resolvers | paste -sd, -) }"
    # machineguard refuses PF if lo0 is skipped (`set skip on lo0`) or if quick/anchor rules precede `com.apple/*`
    echo "nat-anchor \"com.apple/*\""
    echo "rdr-anchor \"com.apple/*\""
    echo "anchor \"com.apple/*\" all"
    echo "block drop all"
    echo "pass quick on lo0 all no state"
    echo "pass in quick from <pbrig_keep> flags any no state"
    echo "pass out quick to <pbrig_keep> flags any no state"
    echo "pass out quick proto { udp tcp } to <pbrig_dns> port 53 keep state label \"pbrig-dns\""
    echo "pass out quick proto tcp user nobody keep state label \"pbrig-proxy\""
    echo "block drop out quick proto udp all label \"pbrig-udp-dropped\""
    echo "block drop quick all label \"pbrig-dropped\""
  } >$D/pf.conf
  pfctl -f $D/pf.conf 2>/dev/null; pfctl -e 2>/dev/null
  pfctl -s rules 2>/dev/null | grep -q pbrig-udp-dropped || die "step firewall: pf did not load $D/pf.conf"
  say "firewall: kept destinations: $(paste -sd' ' $D/keep.txt)"
}

fw_down_mac() {
  # only when fw_up_mac ran (pf.was written): down without up must not touch a pf it never loaded
  [ -f $D/pf.was ] || return 0
  pfctl -f /etc/pf.conf >/dev/null 2>&1
  [ "$(cat $D/pf.was)" = enabled ] || pfctl -d >/dev/null 2>&1
}

up() {
  local mode=${1:-env}
  [ "$mode" = env ] || [ "$mode" = pac ] || die "mode is env or pac, not $mode"
  [ -e $D/mode ] && die "already up ($(cat $D/mode)); run down first"
  mkdir -p $D && echo "$mode" >$D/mode
  install_mitm; start_mitm; trust_ca; set_proxy "$mode"
  [ "$OS" = Darwin ] && trust_watch
  if [ "$OS" = Linux ]; then fw_up_linux; else fw_up_mac; fi
  say "up: mode $mode, proxy $PROXY, PAC $PAC, log $LOG; shell settings: . $D/env.sh"
}

down() {
  [ -s $D/trust-watch.pid ] && kill "$(cat $D/trust-watch.pid)" 2>/dev/null
  pkill -x mitmdump 2>/dev/null # by name: -f would match any command line naming it
  # a pool host is reused: the proxy port and its log writes must really be gone before $D is removed
  for _ in $(seq 40); do pgrep -x mitmdump >/dev/null 2>&1 || break; sleep 0.25; done
  pkill -9 -x mitmdump 2>/dev/null || true
  if [ "$OS" = Linux ]; then fw_down_linux; else fw_down_mac; fi
  untrust_ca; unset_proxy
  [ "$OS" = Darwin ] && trust_right restore
  rm -rf $D
  say "down: proxy stopped, firewall, CA and proxy settings restored, $D removed"
}

verify() { # exit 0 only when the rig holds: direct and UDP fail, the proxy works with the OS-trusted CA
  local bad=0 code
  if as_user curl -sS --noproxy '*' -m 10 -o /dev/null https://example.com 2>/dev/null; then
    say "FAIL direct HTTPS to example.com left the box"; bad=1; else say "ok   direct HTTPS is blocked"; fi
  if as_user python3 -c '
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(3)
query = bytes.fromhex("abcd01000001000000000000076578616d706c6503636f6d0000010001")
for server in sys.argv[1:]:
    try:
        s.sendto(query, (server, 53)); s.recvfrom(512); sys.exit(0)
    except OSError:
        pass
sys.exit(1)' $(printf '%s\n' 1.1.1.1 9.9.9.9 | grep -vxF "$(resolvers)"); then
    say "FAIL a UDP DNS query to a public resolver that is not the system's was answered"; bad=1
  else say "ok   UDP to the internet is blocked"; fi
  code=$(as_user curl -sS -m 30 -x $PROXY -o /dev/null -w '%{http_code}' https://example.com 2>&1)
  if [ "$code" = 200 ]; then say "ok   https://example.com via the proxy, OS-trusted mitmproxy CA"
  else say "FAIL https://example.com via the proxy: $code"; bad=1; fi
  if as_user curl -sv -m 30 -x $PROXY -o /dev/null https://example.com 2>&1 | grep -qi 'issuer:.*mitmproxy'; then
    say "ok   the certificate seen through the proxy is mitmproxy's"; else say "FAIL the proxy did not inspect TLS"; bad=1; fi
  local ss_dir ss_pid ss_port before
  ss_dir=$(mktemp -d /tmp/pbrig-ss.XXXXXX)
  printf '[req]\ndistinguished_name=dn\nx509_extensions=v3\nprompt=no\n[dn]\nCN=127.0.0.1\n[v3]\nsubjectAltName=IP:127.0.0.1\n' >"$ss_dir/openssl.cnf"
  if openssl req -x509 -newkey rsa:2048 -nodes -keyout "$ss_dir/key.pem" -out "$ss_dir/cert.pem" -days 1 -config "$ss_dir/openssl.cnf" >/dev/null 2>&1; then
    python3 - "$ss_dir/cert.pem" "$ss_dir/key.pem" "$ss_dir/port" <<'PY' >/dev/null 2>&1 &
import socket, ssl, sys
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(sys.argv[1], sys.argv[2])
srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
srv.bind(('127.0.0.1', 0))
srv.listen(8)
with open(sys.argv[3], 'w') as f:
    f.write(str(srv.getsockname()[1]))
while True:
    c, _ = srv.accept()
    try:
        ctx.wrap_socket(c, server_side=True).close()
    except OSError:
        c.close()
PY
    ss_pid=$!
    for _ in $(seq 50); do [ -s "$ss_dir/port" ] && break; sleep 0.1; done
    ss_port=$(cat "$ss_dir/port" 2>/dev/null)
    before=$(wc -l <$LOG)
    if [ -n "$ss_port" ]; then
      code=$(as_user curl -sS -m 15 -x $PROXY --noproxy pbrig-none -o /dev/null -w '%{http_code}' "https://127.0.0.1:$ss_port/" 2>/dev/null)
    else
      code=000
    fi
    kill "$ss_pid" 2>/dev/null; wait "$ss_pid" 2>/dev/null || true
    if [ "$code" != 200 ] && [ "$code" != 000 ] &&
       tail -n +$((before + 1)) $LOG | grep -qE "TLS-FAIL-SERVER[[:space:]]+127\.0\.0\.1:$ss_port[[:space:]].*self-signed"; then
      say "ok   a self-signed upstream is refused (HTTP $code)"
    else
      say "FAIL self-signed upstream not refused ($code)"; bad=1
    fi
  else
    say "FAIL could not generate local self-signed test certificate"; bad=1
  fi
  rm -rf "$ss_dir"
  if curl -fs -m 5 $PAC | grep -q "PROXY 127.0.0.1:$PORT"; then say "ok   $PAC is served"
  else say "FAIL $PAC is not served"; bad=1; fi
  return $bad
}

status() {
  [ -e $D/mode ] || { say "down"; return 1; }
  say "mode $(cat $D/mode); mitmdump: $(pgrep -x mitmdump | paste -sd' ' -)"
  echo "== CONNECTed hosts (count host:port)"
  awk -F'\t' '$2=="CONNECT"{print $3}' $LOG | sort | uniq -c | sort -rn
  echo "== TLS failures and errors (count kind target)"
  awk -F'\t' '$2 ~ /^(TLS-FAIL|ERROR)/{print $2, $3}' $LOG | sort | uniq -c | sort -rn
  echo "== firewall"
  if [ "$OS" = Linux ]; then
    for ipt in iptables ip6tables; do
      echo "-- $ipt (first OUTPUT rule must be PBRIG): $($ipt -S OUTPUT | sed -n 2p)"
      $ipt -L PBRIG -v -n -x | sed 1,2d | cut -c1-150 # pkts bytes target proto ... destination match
    done
  else
    pfctl -s rules 2>/dev/null | grep -c pbrig | sed 's/^/-- pbrig rules loaded: /'
    pfctl -s labels 2>/dev/null | awk '{print "  " $1 " evaluations " $2 " pkts " $3}'
  fi
  echo "== proxy log tail"
  tail -n "${PBRIG_TAIL:-40}" $LOG
  if [ "$OS" = Darwin ] && [ -s $D/trust-watch.log ]; then
    echo "== trust-watch log"
    cat $D/trust-watch.log
  fi
}

case ${1:-} in
  up) [ "$(id -u)" = 0 ] || die "run as root"; up "${2:-env}" ;;
  down) [ "$(id -u)" = 0 ] || die "run as root"; down ;;
  trust) [ "$(id -u)" = 0 ] || die "run as root"; [ -e $D/mode ] || die "rig is down"
    trust_ca; say "trust: the mitmproxy CA is in the OS store" ;;
  untrust) [ "$(id -u)" = 0 ] || die "run as root"; [ -e $D/mode ] || die "rig is down"
    untrust_ca; say "untrust: the mitmproxy CA is out of the OS store (the proxy still intercepts TLS)" ;;
  verify) [ "$(id -u)" = 0 ] || die "run as root"; verify ;;
  status) [ "$(id -u)" = 0 ] || die "run as root"; status ;;
  *) sed -n 2,7p "$0"; exit 2 ;;
esac
