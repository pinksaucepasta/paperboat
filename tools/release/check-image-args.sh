#!/bin/sh
# usage: check-image-args.sh [SENTRY_PROJECT_PATTERN]
# Refuses an image build whose arguments are malformed, before anything is compiled. The values come from the environment;
# version and commit are required, the others are checked when set.
set -eu

want() { # NAME PATTERN
  eval "value=\${$1-}"
  printf '%s\n' "$value" | grep -Eq "^$2\$" || { echo "image build: $1 is missing or malformed" >&2; exit 1; }
}
optional() { eval "[ -z \"\${$1-}\" ]" || want "$1" "$2"; }

want PAPERBOAT_VERSION '[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.(0|[1-9][0-9]*)'
want PAPERBOAT_COMMIT '[0-9a-f]{40}'
# The address goes into -ldflags: no character outside an address's.
case "${PAPERBOAT_SENTRY_DSN-}" in *[!A-Za-z0-9:/@.-]*) echo 'image build: PAPERBOAT_SENTRY_DSN is malformed' >&2; exit 1 ;; esac
optional PAPERBOAT_SENTRY_DSN "https://[A-Za-z0-9]+@[A-Za-z0-9.-]+(:[0-9]+)?/${1:-[A-Za-z0-9/.-]+}"
optional PAPERBOAT_DEFAULT_RELEASE_BASE_URL 'https://[a-z0-9.-]+'
optional PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN '[a-z0-9-]+(\.[a-z0-9-]+)+'
optional PAPERBOAT_DEFAULT_SSH_ENDINGS '[a-z0-9.-]+(,[a-z0-9.-]+)*'
