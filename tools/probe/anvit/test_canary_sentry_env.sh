#!/bin/sh
# canary-sentry-env.sh pipes the machine script into every named container once, saves the old /etc/environment first, and the machine
# script writes the environment into a root it can be pointed at (stubbed docker/systemctl).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
mkdir "$t/bin" "$t/root"
printf '#!/bin/sh\necho "docker $*" >>%s/calls\nif [ "$1" = exec ] && [ "$2" = -i ]; then sh -c "cat >%s/script"; fi\n' "$t" "$t" >"$t/bin/docker"
chmod +x "$t/bin/docker"
# the wrapper writes its backup under /var/lib; point it at the temp dir
sed "s#/var/lib/paperboat-probe/sentry-env-backup#$t/backup#; s#\$(cd \"\$(dirname \"\$0\")\" \&\& pwd)#$here#" "$here/canary-sentry-env.sh" >"$t/wrapper.sh"
PATH="$t/bin:$PATH" sh "$t/wrapper.sh" pb-canary-x pb-pair-x >"$t/out"
[ "$(grep -c 'exec -i' "$t/calls")" = 2 ] && [ -d "$t/backup/pb-canary-x" ] && [ -d "$t/backup/pb-pair-x" ] || { cat "$t/calls"; echo FAIL wrapper; exit 1; }
# machine script against a scratch root: run its body with paths rewritten and a stub systemctl
sed "s#/etc/#$t/root/#g" "$here/../canary-sentry-env.sh" >"$t/machine.sh"
printf '#!/bin/sh\necho "$*" >>%s/systemctl\n' "$t" >"$t/bin/systemctl"; chmod +x "$t/bin/systemctl"
PATH="$t/bin:$PATH" sh "$t/machine.sh"; PATH="$t/bin:$PATH" sh "$t/machine.sh" # twice: idempotent
[ "$(grep -c '^PB_SENTRY_ENVIRONMENT=canary$' "$t/root/environment")" = 1 ] || { echo FAIL environment; exit 1; }
grep -q 'DefaultEnvironment=PB_SENTRY_ENVIRONMENT=canary' "$t/root/systemd/system.conf.d/paperboat-sentry-canary.conf" || { echo FAIL dropin; exit 1; }
grep -q 'set-environment PB_SENTRY_ENVIRONMENT=canary' "$t/systemctl" || { echo FAIL systemctl; exit 1; }
echo ok
