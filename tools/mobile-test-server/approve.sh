#!/usr/bin/env bash
# Throwaway test servers only: signs one fixed test user in without WorkOS, so the Paperboat app (or pb) can be tested
# against a server that has no identity provider. It seeds the user and a signed-in browser session in the
# test database, as TestE2EServe does (server/internal/app/e2e_postgres_test.go), then approves a device code
# through the server's own route (POST /v1/auth/device/requests/{code}/approve), as the console's approval page
# does. Never compiled into the server, pb or the app.
#
#   PSQL='docker exec -i pbtest-pg psql -U postgres -d paperboat' tools/mobile-test-server/approve.sh API_URL CODE [WORKSPACE]
# The Paperboat app signs in with no workspace; a computer enrolling (pb login) joins one, such as `personal`.
set -euo pipefail
usage="usage: PSQL='<psql for the throwaway test database>' approve.sh API_URL USER_CODE [WORKSPACE]"
api=${1:?$usage}
code=${2:?$usage}
workspace=${3:-}
: "${PSQL:?$usage}"
[[ $api == https://* ]] || { echo "approve.sh: API_URL must be https://" >&2; exit 2; }
[[ $code =~ ^[A-Za-z0-9-]{4,32}$ ]] || { echo "approve.sh: the code holds letters, digits and '-' only" >&2; exit 2; }
[[ $workspace =~ ^[A-Za-z0-9_-]{0,64}$ ]] || { echo "approve.sh: WORKSPACE holds letters, digits, '_' and '-' only" >&2; exit 2; }

user=usr_mobile_test
# The console's origin, which the server checks on browser requests: pbh serves it at app.<domain>.
origin=${ORIGIN:-$(sed -E 's#^https://api\.#https://app.#; s#/+$##' <<<"$api")}
# A database with any real account is not a throwaway one: refuse before writing anything. Test accounts
# (@example.test, e.g. the second user for session sharing) do not count.
others=$($PSQL -tAq -v ON_ERROR_STOP=1 -c "SELECT count(*) FROM paperboat.users WHERE id <> '$user' AND coalesce(lower(primary_email), '') NOT LIKE '%@example.test'")
[[ $others == 0 ]] || { echo "approve.sh: the database has $others other accounts; refusing (throwaway test databases only)" >&2; exit 3; }

state=${XDG_STATE_HOME:-$HOME/.local/state}/pb-mobile-test
mkdir -p "$state" && chmod 700 "$state"
if [[ ! -s $state/session ]]; then
	# head -c on the device, not tr|head: under pipefail tr dies of SIGPIPE.
	(umask 077; for _ in 1 2; do head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'; echo; done >"$state/session")
fi
{ read -r session; read -r csrf; } <"$state/session"
hash() { printf %s "$1" | sha256sum | cut -d' ' -f1; }

$PSQL -q -v ON_ERROR_STOP=1 -v user="$user" -v s="$(hash "$session")" -v c="$(hash "$csrf")" <<'SQL'
INSERT INTO paperboat.users(id,workos_subject,primary_email,status)
	VALUES (:'user','mobile_test','app-test@example.test','active') ON CONFLICT (id) DO NOTHING;
INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at,workos_session_id,workos_access_expires_at)
	VALUES ('session_mobile_test',:'user',:'s',:'c',now()+interval '7 days','session_mobiletest',now()+interval '7 days')
	ON CONFLICT (id) DO UPDATE SET session_hash=EXCLUDED.session_hash, csrf_hash=EXCLUDED.csrf_hash,
		expires_at=EXCLUDED.expires_at, workos_access_expires_at=EXCLUDED.workos_access_expires_at;
SQL

body=()
[[ -z $workspace ]] || body=(-H 'Content-Type: application/json' -d "{\"workspace_id\":\"$workspace\"}")
curl -sS --fail-with-body --max-time 20 -X POST "${body[@]}" "${api%/}/v1/auth/device/requests/$code/approve" \
	-H "Cookie: __Host-pb-session=$session; __Host-pb-csrf=$csrf" -H "X-CSRF-Token: $csrf" -H "Origin: $origin" -o /dev/null \
	|| { echo "approve.sh: the server refused code $code (expired, already used, mistyped; a computer needs WORKSPACE)" >&2; exit 4; }
echo "approved $code for the test account"
