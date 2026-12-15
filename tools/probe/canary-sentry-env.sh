#!/bin/sh
# Run INSIDE a canary or pair machine (as root): everything the machine reports to Sentry/GlitchTip is environment `canary`, never
# `production` (PB_SENTRY_ENVIRONMENT, cli/internal/errorreport/signals.go). /etc/environment (pam_env) reaches every ssh command the
# probes run as pbt, i.e. each `pb exec/ssh/send/...` and the account probe's enroll, login and revoke; the systemd manager drop-in
# reaches every pb service started in the machine from now on (running services keep their environment until they restart or update).
# canary-setup.sh pipes this in before `pb install`; tools/probe/device/canary-sentry-env.sh applies it to machines that already run.
set -eu
grep -qx 'PB_SENTRY_ENVIRONMENT=canary' /etc/environment 2>/dev/null || echo 'PB_SENTRY_ENVIRONMENT=canary' >>/etc/environment
mkdir -p /etc/systemd/system.conf.d
printf '[Manager]\nDefaultEnvironment=PB_SENTRY_ENVIRONMENT=canary\n' >/etc/systemd/system.conf.d/paperboat-sentry-canary.conf
systemctl set-environment PB_SENTRY_ENVIRONMENT=canary
