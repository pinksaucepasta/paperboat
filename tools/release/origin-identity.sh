#!/usr/bin/env bash
# Writes the SSH identity and known hosts of the release origin into ~/.ssh.
# usage (a release workflow step, from cli/): bash ../tools/release/origin-identity.sh
# env: PAPERBOAT_RELEASE_SSH_KEY PAPERBOAT_RELEASE_KNOWN_HOSTS
set -euo pipefail
test -n "$PAPERBOAT_RELEASE_SSH_KEY" || { echo 'PAPERBOAT_RELEASE_SSH_KEY is required' >&2; exit 1; }
test -n "$PAPERBOAT_RELEASE_KNOWN_HOSTS" || { echo 'PAPERBOAT_RELEASE_KNOWN_HOSTS is required' >&2; exit 1; }
install -d -m 0700 "$HOME/.ssh"
printf '%s\n' "$PAPERBOAT_RELEASE_SSH_KEY" > "$HOME/.ssh/paperboat-release"
printf '%s\n' "$PAPERBOAT_RELEASE_KNOWN_HOSTS" > "$HOME/.ssh/known_hosts"
chmod 0600 "$HOME/.ssh/paperboat-release" "$HOME/.ssh/known_hosts"
