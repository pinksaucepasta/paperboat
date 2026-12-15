#!/bin/sh
# network.sh against a fake docker (records its commands, keeps the network's state in a file) and a fake ip.
set -eu
here=$(cd "$(dirname "$0")" && pwd); w=$(mktemp -d); trap 'rm -rf "$w"' EXIT
cat >"$w/docker" <<'F'
#!/bin/sh
echo "$*" >>"$W/log"
case "$1 $2" in
  "network inspect") [ -f "$W/net" ] || exit 1
    case "$*" in *EnableIPv6*) cat "$W/net";; *) echo "pb-canary pb-pair";; esac;;
  "inspect pb-canary") echo "--alias pb-canary --alias canary ";;
  "inspect pb-pair") echo;;
  "network create") case "$*" in *--ipv6*) echo "true 172.18.0.0/16 $5" >"$W/net";; *) echo "false 172.18.0.0/16" >"$W/net";; esac;;
  "network rm") rm -f "$W/net";;
esac
F
cat >"$w/ip" <<'F'
#!/bin/sh
[ -n "${V6:-}" ] || exit 0
case "$*" in
  *route*) echo "default via fe80::1 dev eth0";;
  *) echo "2: eth0 inet6 fd7a:115c:a1e0::3037:974c/128 scope global"; echo "2: eth0 inet6 $V6/64 scope global";;
esac
F
chmod +x "$w/docker" "$w/ip"
run() { rm -f "$w/log"; W=$w DOCKER=$w/docker IP=$w/ip V6=$1 sh "$here/network.sh" >/dev/null; }
ok() { grep -qx -- "$1" "$w/log" || { echo "missing '$1' in:"; cat "$w/log"; exit 1; }; }
no() { ! grep -q -- "$1" "$w/log" || { echo "unexpected '$1' in:"; cat "$w/log"; exit 1; }; }
S="network create --ipv6 --subnet 2a01:4f9:c014:3ea2:7072::/80 pb-probe"
run 2a01:4f9:c014:3ea2::1; ok "$S"; no disconnect                               # none: created with a slice of the host /64
run 2a01:4f9:c014:3ea2::1; no "network create"                                  # already right: untouched
run ""; ok "network disconnect pb-probe pb-canary"; ok "network rm pb-probe"; ok "network create pb-probe"   # host has no IPv6
ok "network connect --alias pb-canary --alias canary pb-probe pb-canary"; ok "network connect pb-probe pb-pair"
run ""; no "network create"                                                      # ipv4 and still no IPv6: untouched
echo "true 172.18.0.0/16 fda2:b3e8:88bc::/64" >"$w/net"                          # docker's ULA network is replaced
run 2a01:4f9:c014:3ea2::1; ok "network rm pb-probe"; ok "$S"; ok "network connect --alias pb-canary --alias canary pb-probe pb-canary"
echo "true 172.18.0.0/16 2a01:4f9:c014:3ea2:7072::/80" >"$w/net"                  # PROBE_IPV6=off: IPv4 only even on a host with a global /64
rm -f "$w/log"; PROBE_IPV6=off W=$w DOCKER=$w/docker IP=$w/ip V6=2a01:4f9:c014:3ea2::1 sh "$here/network.sh" >/dev/null; ok "network rm pb-probe"; ok "network create pb-probe"
echo ok
