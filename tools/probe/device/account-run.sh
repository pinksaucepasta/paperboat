#!/bin/sh
# Runs the account probe (canary.py --account: WorkOS sign-in, enroll, device login, revoke, sign-out); run-every.sh calls it once an hour.
ACCOUNT_EMAIL=$(cat /secret/email) exec python3 /opt/probe/tools/probe/canary.py --account
