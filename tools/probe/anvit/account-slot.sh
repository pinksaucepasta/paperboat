#!/bin/sh
# Runs the account probe (canary.py --account: WorkOS sign-in, enroll, device login, revoke, sign-out) only in this node's slot of the hour
# rotation: hour N belongs to node N mod ACCOUNT_SLOTS, so the three nodes together sign in once an hour, as one canary did.
[ $(( $(date +%s) / 3600 % ${ACCOUNT_SLOTS:-3} )) -eq "${ACCOUNT_SLOT:?}" ] || exit 0
ACCOUNT_EMAIL=$(cat /secret/email) exec python3 /opt/probe/tools/probe/canary.py --account
