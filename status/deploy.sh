#!/usr/bin/env bash
# Set up and update the status Worker on Cloudflare with an account-scoped token (no zone permissions): the D1 schema, the page build, the
# Worker (static assets + /api + cron), its vars and secrets, and its custom domain. Day to day the Worker is deployed by Workers Builds from
# git (see the private runbook); this script is for the first deploy, for secrets/vars changes, and as the fallback when that is not connected.
# Inputs, all outside the repo, mode 0600, in ~/.config/paperboat-status (override with STATUS_CONFIG_DIR):
#   cloudflare.env  CLOUDFLARE_API_TOKEN, CLOUDFLARE_ACCOUNT_ID
#   deploy.env      STATUS_HOST (the page's hostname), NET_CHECK_URL (the cron vantage's own-internet URL), MAIL_ENDPOINT, MAIL_FROM,
#                   STATUS_NODES_URL (the server's /v1/operations/status/nodes: the relay and edge components),
#                   EDGE_CHECK_URL + EDGE_EXPECT (optional: an https URL every edge serves, and a string its answer holds; the Worker then
#                   asks each edge over TLS instead of a TCP connect; the same values as the probe device's edge_check_url/edge_expect)
#   probe-<vantage>.key  one signing key per probe host      admin.token  the admin panel's bearer token
#   nodes.token     the server's PAPERBOAT_STATUS_NODES_TOKEN (the relay and edge components come from the server's managed nodes)
#   alerts.token    the bearer token of the read-only alert log (GET /api/alerts), for the relay that forwards canary alerts (optional)
#   alert-mail-to   the owner's address for canary alert mail, kept as a Worker secret (needs mail.key; alerts are stored and pullable without it)
#   checks.json     the cron's own checks [{unit,url,expect?,redirect?}]      mail.key  mail provider key (optional)
# usage: status/deploy.sh
set -euo pipefail
cfg=${STATUS_CONFIG_DIR:-$HOME/.config/paperboat-status}
set -a; . "$cfg/cloudflare.env"; . "$cfg/deploy.env"; set +a
here=$(cd "$(dirname "$0")" && pwd)
: "${CLOUDFLARE_API_TOKEN:?}" "${CLOUDFLARE_ACCOUNT_ID:?}" "${STATUS_HOST:?}" "${NET_CHECK_URL:?}"
wr() { (cd "$here" && npx --no-install wrangler "$@"); }
cf() { curl -fsS -H "authorization: Bearer $CLOUDFLARE_API_TOKEN" -H 'content-type: application/json' "$@"; }
acct=https://api.cloudflare.com/client/v4/accounts/$CLOUDFLARE_ACCOUNT_ID

wr d1 info paperboat-status >/dev/null 2>&1 || { wr d1 create paperboat-status >/dev/null; echo "created the D1 database: put its id in wrangler.jsonc and rerun" >&2; exit 1; }
wr d1 execute paperboat-status --remote --file schema.sql >/dev/null
(cd "$here/.." && bun install --frozen-lockfile >/dev/null) && (cd "$here" && bun run build >/dev/null)

mail=(); [ ! -f "$cfg/mail.key" ] || mail=(--var "MAIL_ENDPOINT:$MAIL_ENDPOINT" --var "MAIL_FROM:$MAIL_FROM")
nodes=(); [ ! -f "$cfg/nodes.token" ] || nodes=(--var "STATUS_NODES_URL:${STATUS_NODES_URL:?STATUS_NODES_URL is needed with nodes.token}")
edge=(); [ -z "${EDGE_CHECK_URL:-}" ] || edge=(--var "EDGE_CHECK_URL:$EDGE_CHECK_URL" --var "EDGE_EXPECT:${EDGE_EXPECT:-}")
wr deploy --var "PUBLIC_ORIGIN:https://$STATUS_HOST" --var "NET_CHECK_URL:$NET_CHECK_URL" ${mail[@]+"${mail[@]}"} ${nodes[@]+"${nodes[@]}"} ${edge[@]+"${edge[@]}"} >/dev/null

# Secrets in one bulk call from a private temp file; nothing is echoed.
tmp=$(umask 077; mktemp -d); trap 'rm -rf "$tmp"' EXIT
python3 - "$cfg" >"$tmp/secrets.json" <<'PY'
import glob, json, os, re, sys
cfg = sys.argv[1]
read = lambda n: open(f"{cfg}/{n}").read().strip()
keys = {os.path.basename(p)[6:-4]: open(p).read().strip() for p in glob.glob(f"{cfg}/probe-*.key")}
# a device name is its vantage: lowercase letters and digits, at most 24 (status/lib/nodes.ts DEVICE_NAME), and not a name the page already uses
bad = [n for n in keys if not re.fullmatch(r"[a-z][a-z0-9]{0,23}", n) or n in ("relay", "edge", "comp", "status", "pair", "cloudflare")]
if bad:
    sys.exit(f"probe-{bad[0]}.key: not a valid device name (lowercase letters and digits, at most 24, not relay/edge/comp/status/pair/cloudflare)")
out = {"PROBE_KEYS": json.dumps(keys), "ADMIN_TOKEN": read("admin.token"), "CHECKS": read("checks.json")}
if os.path.exists(f"{cfg}/mail.key"):
    out["MAIL_KEY"] = read("mail.key")
if os.path.exists(f"{cfg}/nodes.token"):
    out["STATUS_NODES_TOKEN"] = read("nodes.token")
if os.path.exists(f"{cfg}/alert-mail-to"):
    out["ALERT_MAIL_TO"] = read("alert-mail-to")
if os.path.exists(f"{cfg}/alerts.token"):
    out["ALERTS_TOKEN"] = read("alerts.token")
print(json.dumps(out))
PY
wr secret bulk "$tmp/secrets.json" >/dev/null

# The custom domain (a Worker custom domain: Cloudflare creates the DNS record itself). Needs the zone id; the token may not be allowed to.
zone=${STATUS_ZONE_ID:-}
if [ -n "$zone" ]; then
  cf -X PUT "$acct/workers/domains" --data "{\"hostname\":\"$STATUS_HOST\",\"service\":\"paperboat-status\",\"environment\":\"production\",\"zone_id\":\"$zone\"}" >/dev/null \
    && echo "attached $STATUS_HOST" || echo "could not attach $STATUS_HOST: Worker paperboat-status > Settings > Domains & Routes > Add > Custom domain" >&2
fi
echo "Done."
