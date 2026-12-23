#!/bin/sh
# The console host's Caddyfile in the Caddy that release.yml pins (policy CI job; needs docker): it adapts and validates, both
# loggers (Caddy's default log and the sites' access log) carry the one (redact) filter, and requests full of credentials sent
# to an upstream that is down (a 502, which Caddy also reports on its default log with the request) leave none in either log.
# console-host/compose.yaml runs exactly this image, so the property holds on the host.
set -eu
cd "$(dirname "$0")"
image=$(sed -n 's/.*PAPERBOAT_SELFHOST_PROXY_IMAGE="\(caddy:2@sha256:[0-9a-f]\{64\}\)".*/\1/p' ../.github/workflows/release.yml)
[ "$(printf '%s' "$image" | grep -c .)" = 1 ] || { echo "test_console_caddy: FAIL: release.yml pins no single caddy image" >&2; exit 1; }
grep -qxF "    image: $image" console-host/compose.yaml ||
  { echo "test_console_caddy: FAIL: console-host/compose.yaml does not run release.yml's $image" >&2; exit 1; }
ct=console-caddy-test-$$
out=$(mktemp -d)
trap 'docker rm -f "$ct" >/dev/null 2>&1; rm -rf "$out"' EXIT
docker run -d --name "$ct" --network none \
  -e PAPERBOAT_CONSOLE_HOST=http://console.example.test -e PAPERBOAT_ADMIN_HOST=http://admin.example.test \
  "$image" sleep infinity >/dev/null
docker cp console-host/Caddyfile "$ct:/etc/caddy/Caddyfile"
docker exec "$ct" caddy adapt --config /etc/caddy/Caddyfile --adapter caddyfile --validate > "$out/adapted.json"
docker exec "$ct" sh -eu -c '
echo "127.0.0.1 console.example.test" >> /etc/hosts
caddy run --config /etc/caddy/Caddyfile --adapter caddyfile >/tmp/stdout.log 2>/tmp/stderr.log &
i=0; until grep -q "serving initial configuration" /tmp/stderr.log; do i=$((i+1)); [ $i -lt 50 ] || exit 1; sleep 0.2; done
for path in "/auth/sign-in?return_to=%2Fcli%2Fauthorize%3Fcode%3DS3CR3T-01" "/github/callback?code=S3CR3T-02&state=S3CR3T-03" \
    "/access-login?transaction_id=S3CR3T-04&switch=1" "/.paperboat/access/login?transaction_id=S3CR3T-05" \
    "/cli/authorize?code=S3CR3T-06" "/api/v1/auth/device/requests/S3CR3T-07/approve" "/github/connect?link=S3CR3T-08" \
    "/api/v1/github/native-links/S3CR3T-09/review"; do
  wget -q -O /dev/null --header "Cookie: pb_session=S3CR3T-10" --header "Authorization: Bearer S3CR3T-11" \
    --header "Proxy-Authorization: Basic S3CR3T-12" --header "Referer: https://console.example.test/cli/authorize?code=S3CR3T-13" \
    --header "Next-Url: /cli/authorize?code=S3CR3T-14" --header "Next-Router-State-Tree: S3CR3T-15" \
    --header "Next-Router-Segment-Prefetch: S3CR3T-16" --header "X-Probe: PROBE-OK" "http://console.example.test$path" & # each waits lb_try_duration for a slot
done
i=0; until [ "$(grep -c PROBE-OK /tmp/stdout.log)" = 8 ]; do i=$((i+1)); [ $i -lt 75 ] || break; sleep 0.2; done
sleep 1
'
docker exec "$ct" cat /tmp/stdout.log > "$out/stdout.log"
docker exec "$ct" cat /tmp/stderr.log > "$out/stderr.log"
python3 - "$out" <<'PY'
import json, pathlib, sys
out = pathlib.Path(sys.argv[1])
fail = lambda why: sys.exit("test_console_caddy: FAIL: " + why)
deleted = {"request>headers>Cookie", "request>headers>Authorization", "request>headers>Proxy-Authorization",
           "request>headers>Referer", "request>headers>Next-Url", "request>headers>Next-Router-State-Tree",
           "request>headers>Next-Router-Segment-Prefetch", "resp_headers>Set-Cookie", "resp_headers>Location",
           "resp_headers>X-Action-Redirect", "resp_headers>X-Nextjs-Rewritten-Query"}
logs = json.loads((out / "adapted.json").read_text())["logging"]["logs"]
access = [name for name, log in logs.items() if any(i.startswith("http.log.access") for i in log.get("include", []))]
if "default" not in logs or not access:
    fail("adapted config has loggers %s, not the default log and an access log" % sorted(logs))
fields = None
for name in ["default"] + access:
    encoder = logs[name].get("encoder", {})
    if encoder.get("format") != "filter" or encoder.get("wrap", {}).get("format") != "json":
        fail("logger %s is not a JSON filter: %s" % (name, encoder))
    if {f for f, v in encoder["fields"].items() if v == {"filter": "delete"}} != deleted:
        fail("logger %s deletes %s" % (name, sorted(encoder["fields"])))
    keys = [op["regexp"] for op in encoder["fields"]["request>uri"].get("operations", [])]
    for want in ("code|state|return_to|transaction_id|link", "/api/v1/auth/device/requests/", "/api/v1/github/native-links/"):
        if not any(want in k for k in keys):
            fail("logger %s does not redact %s in the URI: %s" % (name, want, keys))
    fields = fields or encoder["fields"]
    if encoder["fields"] != fields:
        fail("logger %s filters differently from the default log" % name)
if "level" in logs["default"]:
    fail("the default log's level changed")
for name in access:  # else every request is written twice against the container log's cap
    if not set(logs[name]["include"]) <= set(logs["default"].get("exclude", [])):
        fail("the default log does not exclude %s's %s" % (name, logs[name]["include"]))
text = {f: (out / f).read_text() for f in ("stdout.log", "stderr.log")}
lines = {f: [json.loads(l) for l in t.splitlines() if l.startswith("{")] for f, t in text.items()}
served = [l for l in lines["stdout.log"] if l.get("status") in (502, 503)]  # no slot runs
errors = [l for l in lines["stderr.log"] if l.get("request", {}).get("uri")]
if len(served) != 8:
    fail("the access log has not one 502 or 503 line per request:\n" + text["stdout.log"])
if [l for l in lines["stderr.log"] if l.get("logger", "").startswith("http.log.access")]:
    fail("access log lines also went to Caddy's default log:\n" + text["stderr.log"])
if {l["request"]["uri"] for l in errors} != {l["request"]["uri"] for l in served}:
    fail("Caddy's default log did not report every failed request:\n" + text["stderr.log"])
# The request headers reach both logs (so the secret ones are missing because they were deleted, not because none were logged).
for l in served + errors:
    if l["request"].get("headers", {}).get("X-Probe") != ["PROBE-OK"]:
        fail("a logged request has no X-Probe header: %s" % json.dumps(l))
for f, t in text.items():
    if "S3CR3T" in t:
        fail("%s holds a credential:\n%s" % (f, "\n".join(l for l in t.splitlines() if "S3CR3T" in l)))
uris = {l["request"]["uri"] for l in lines["stdout.log"] if "request" in l}
for want in ("/github/callback?code=REDACTED&state=REDACTED", "/access-login?transaction_id=REDACTED&switch=1",
             "/api/v1/auth/device/requests/REDACTED/approve", "/auth/sign-in?return_to=REDACTED"):
    if want not in uris:
        fail("the access log lost the request's path: no %s in %s" % (want, sorted(uris)))
print("test_console_caddy: ok (%d access lines, %d default log lines)" % (len(lines["stdout.log"]), len(lines["stderr.log"])))
PY
