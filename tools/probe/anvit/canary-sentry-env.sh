#!/bin/sh
# Apply tools/probe/canary-sentry-env.sh to canary and pair machines that already run. On a node host, as root or with sudo docker:
#   tools/probe/anvit/canary-sentry-env.sh pb-canary-b pb-pair-b pb-canary-t     (eu: pb-canary-eu pb-pair-eu; us: pb-canary-us pb-pair-us)
# Idempotent. No container or service is restarted and nothing else on the host is touched. Each machine's previous /etc/environment
# is saved under /var/lib/paperboat-probe/sentry-env-backup/<container>/ first. Run it again after recreating a machine without canary-setup.sh.
set -eu
[ $# -gt 0 ] || { sed -n '2,3p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }
here=$(cd "$(dirname "$0")" && pwd)
backup=/var/lib/paperboat-probe/sentry-env-backup
for ct in "$@"; do
  mkdir -p "$backup/$ct"
  [ -e "$backup/$ct/environment" ] || docker exec "$ct" sh -c 'cat /etc/environment 2>/dev/null || true' >"$backup/$ct/environment"
  docker exec -i "$ct" sh <"$here/../canary-sentry-env.sh"
  echo "$ct: PB_SENTRY_ENVIRONMENT=canary (previous /etc/environment saved in $backup/$ct)"
done
