#!/bin/sh
# Makes the docker network pb-probe (README.md) match the host: IPv6 when the host has a default IPv6 route, IPv4 only otherwise,
# so the canaries reach Cloudflare the way a normal machine on that host does (eu-1's IPv4 route to it is slow and jittery).
# The IPv6 subnet is a slice of the host's own global /64 (docker masquerades it, so it never appears on the wire): a container with a
# ULA address (docker's default) ranks IPv4 first (RFC 6724 label rule), a global-scope one ranks IPv6 first, like on a normal machine.
# A network of the other kind is recreated: its containers are detached, the network removed and created again, and the containers
# attached again with their aliases (a few seconds; compose's `up` never has to touch them).
#   PROBE_IPV6=off   IPv4 only whatever the host has: for a host whose IPv6 source address is not static (the probes' egress address is
#                    what a front door matches during a server rollout, README.md "Identity")
#   DOCKER, IP   the docker and ip commands (the test replaces them)
set -eu
D=${DOCKER:-docker} I=${IP:-ip} NET=pb-probe sub=
if [ "${PROBE_IPV6:-auto}" != off ] && [ -n "$($I -6 route show default 2>/dev/null)" ]; then   # Tailscale's fd7a:: address is no route and no global /64
  a=$($I -6 -o addr show scope global | awk '$4 ~ /\/64$/ && $4 !~ /^f[cd]/ {print $4; exit}'); a=${a%%::*}
  case $a in *:*:*:*) sub=$a:7072::/80;; *) echo "$NET: no global /64 address on this host's IPv6 route" >&2; exit 1;; esac
fi
have=$($D network inspect $NET -f '{{.EnableIPv6}}{{range .IPAM.Config}} {{.Subnet}}{{end}}' 2>/dev/null || echo none)
case $have in "false "*) [ -n "$sub" ] || { echo "$NET: ipv4 only, nothing to do"; exit 0; };; "true "*" $sub") [ -z "$sub" ] || { echo "$NET: ipv6 $sub, nothing to do"; exit 0; };; esac
cts=
if [ "$have" != none ]; then
  for c in $($D network inspect $NET -f '{{range .Containers}}{{.Name}} {{end}}'); do
    a=$($D inspect "$c" -f '{{range (index .NetworkSettings.Networks "'$NET'").Aliases}}--alias {{.}} {{end}}')
    cts="$cts$c|$a
"
    $D network disconnect $NET "$c"
  done
  $D network rm $NET >/dev/null
fi
if [ -n "$sub" ]; then $D network create --ipv6 --subnet "$sub" $NET >/dev/null; else $D network create $NET >/dev/null; fi
printf %s "$cts" | while IFS='|' read -r c a; do [ -z "$c" ] || $D network connect $a $NET "$c"; done
echo "$NET: ${sub:-ipv4 only}"
