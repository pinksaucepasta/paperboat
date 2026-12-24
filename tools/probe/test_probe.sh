#!/usr/bin/env bash
# Self-check for probe.sh with a fake pb and a local origin: a healthy run passes every step; a broken exec
# fails every step that runs pb exec and nothing else, and the run exits 1.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); d=$(mktemp -d)
mkdir -p "$d/bin" "$d/home/canary-www" "$d/home/Downloads/Paperboat"
python3 -u -m http.server 0 --bind 127.0.0.1 --directory "$d/home/canary-www" >"$d/server.log" 2>&1 & # port 0: never a taken one
server=$!; trap 'kill $server; rm -rf "$d"' EXIT
cat >"$d/bin/pb" <<FAKE
#!/usr/bin/env bash
case \$1 in
  --workspace) [ -z "\${FAKE_TEAM_FAIL:-}" ] || { echo 'team machine unreachable' >&2; exit 1; }; shift 2; exec "\$0" "\$@" ;;
  exec) [ -z "\${FAKE_FAIL:-}" ] || { echo 'machine unreachable' >&2; exit 1; }; shift 3; "\$@" ;;
  ssh) shift 3; "\$@" ;;
  machine) echo '{"data":{"items":[{"name":"b"},{"name":"a"}]}}' ;;
  send) cp "\$2" "\$HOME/Downloads/Paperboat/"; echo "\$(basename \$2): delivered to \$HOME/Downloads/Paperboat on peer" ;;
  inbox) [ "\${3:-}" = --json ] || { echo "\$HOME/Downloads/Paperboat"; exit; }
    echo '{"data":{"path":"'"\$HOME"'/Downloads/Paperboat"}}' ;;
  tunnel) [ "\$2" != delete ] || exit 0; [ -z "\${FAKE_TEMPORARY_FAIL:-}" ] || exit 1
    port=\$2; [ -z "\${FAKE_EDGE_PORT:-}" ] || { echo "\$2" >"$d/origin-port"; port=\$FAKE_EDGE_PORT; }
    echo '{"data":{"id":"p1","stable_endpoint":"http://'"\${FAKE_TEMPORARY_HOST:-127.0.0.1}"':'"\$port"'"}}' ;;
esac
FAKE
chmod +x "$d/bin/pb"
for _ in $(seq 50); do port=$(sed -n 's/^Serving HTTP on .* port \([0-9]*\) .*/\1/p' "$d/server.log"); [ -n "$port" ] && break; sleep 0.1; done
[ -n "$port" ] || { echo "test origin did not start: $(cat "$d/server.log")"; exit 1; }
# A fake control plane for console_reads, and A's sign-in to it in the CLI's file credential store. The file
# "api-mode" names the routes that misbehave.
cat >"$d/api.py" <<'API'
import http.server, os, sys, time
state = sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        path = self.path.partition("?")[0]
        with open(state + "/api-requests", "a") as log:
            log.write(path + "\n")
        mode = open(state + "/api-mode").read().split() if os.path.exists(state + "/api-mode") else []
        status, body = 200, b'{"data":{}}'
        if self.headers.get("Authorization") != "Bearer TOKENFIXTURE":
            status = 401
        elif "slow" in mode and path == "/v1/usage":
            time.sleep(7)
        elif "empty" in mode and path == "/v1/billing/workspaces/personal":
            body = b""
        elif "unavailable" in mode and path == "/v1/machines/summary":
            status = 503
        try:
            self.send_response(status)
            self.send_header("Support-Reference", "support_11111111-2222-4333-8444-555555555555")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        except OSError:
            pass
server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
print(server.server_address[1], flush=True)
server.serve_forever()
API
: >"$d/api.log"; python3 -u "$d/api.py" "$d" >"$d/api.log" 2>&1 & api=$!
trap 'kill $server $api; rm -rf "$d"' EXIT
for _ in $(seq 50); do api_port=$(sed -n '1s/^\([0-9]*\)$/\1/p' "$d/api.log"); [ -n "$api_port" ] && break; sleep 0.1; done
[ -n "$api_port" ] || { echo "fake API did not start: $(cat "$d/api.log")"; exit 1; }
mkdir -p "$d/home/.config/paperboat/credentials/profiles" "$d/home/.config/paperboat/credentials/secrets"
echo "{\"issuer\":\"http://127.0.0.1:$api_port\",\"access_secret_ref\":\"canary-access\",\"updated_at\":\"2026-12-01T00:00:00Z\"}" >"$d/home/.config/paperboat/credentials/profiles/canary.json"
printf TOKENFIXTURE >"$d/home/.config/paperboat/credentials/secrets/canary-access.secret"
export RUN_A="env PATH=$d/bin:$PATH HOME=$d/home XDG_CONFIG_HOME=$d/home/.config CANARY_T=fixture" RUN_B="env PATH=$d/bin:$PATH HOME=$d/home XDG_CONFIG_HOME=$d/home/.config CANARY_T=fixture" PB=pb
export CANARY_A=a CANARY_B=b CANARY_PORT=$port CANARY_TUNNEL_URL=http://127.0.0.1:$port PROBE_STEP_TIMEOUT=10 CANARY_ENV_NAME=CANARY_T CANARY_ENV_VALUE=fixture
out=$("$here/probe.sh") || { echo "healthy run failed: $out"; exit 1; }
[ "$(grep -c '"ok":true' <<<"$out")" = 10 ] || { echo "healthy run: $out"; exit 1; }
[ "$(sort -u "$d/api-requests" | tr '\n' ' ')" = "/v1/billing/workspaces/personal /v1/billing/workspaces/personal/products /v1/client-configuration /v1/machines /v1/machines/overview /v1/machines/summary /v1/me /v1/usage /v1/workspaces " ] ||
  { echo "console_reads did not read every dashboard route: $(sort -u "$d/api-requests")"; exit 1; }
# A slow, an empty and a failing read each fail console_reads, all named in one run; the token is never printed.
echo "slow empty unavailable" >"$d/api-mode"
out=$(PROBE_STEPS=console_reads "$here/probe.sh") && { echo "broken console reads passed: $out"; exit 1; }
for expected in 'GET /v1/usage: timed out after 5 s' 'GET /v1/billing/workspaces/personal: HTTP 200 with an empty body' 'GET /v1/machines/summary: HTTP 503' \
  '"step":"console_reads","ok":false' '"references":\["support_11111111-2222-4333-8444-555555555555"\]'; do
  grep -q "$expected" <<<"$out" || { echo "console_reads missed $expected: $out"; exit 1; }
done
! grep -q 'TOKENFIXTURE\|GET /v1/me\|GET /v1/workspaces' <<<"$out" || { echo "console_reads reported a passing route or the token: $out"; exit 1; }
rm "$d/api-mode"
[ -z "$(ls "$d/home/Downloads/Paperboat")" ] || { echo "received file left in the Inbox"; exit 1; }
# A value that did not arrive fails the env_exec step only (and never prints the expected value).
if out=$(CANARY_ENV_VALUE=other "$here/probe.sh"); then echo "wrong ENV value passed: $out"; exit 1; fi
grep -q '"step":"env_exec","ok":false' <<<"$out" && [ "$(grep -c '"ok":false' <<<"$out")" = 1 ] && ! grep -q other <<<"$out" || { echo "env_exec: $out"; exit 1; }
if out=$(FAKE_FAIL=1 "$here/probe.sh"); then echo "broken exec passed: $out"; exit 1; fi
grep -q '"step":"exec_a_to_b","ok":false,"seconds":[0-9]*,"error":"a -> b: machine unreachable"' <<<"$out"
grep -q '"step":"exec_b_to_a","ok":false' <<<"$out"
[ "$(grep -c '"ok":true' <<<"$out")" = 7 ] || { echo "broken exec run: $out"; exit 1; }
# A team machine is probed in the team workspace when configured; its failure fails team_exec only.
out=$(CANARY_TEAM=t CANARY_TEAM_MACHINE=c "$here/probe.sh") || { echo "team run failed: $out"; exit 1; }
grep -q '"step":"team_exec","ok":true' <<<"$out" || { echo "team step missing: $out"; exit 1; }
if out=$(FAKE_TEAM_FAIL=1 CANARY_TEAM=t CANARY_TEAM_MACHINE=c "$here/probe.sh"); then echo "broken team exec passed: $out"; exit 1; fi
grep -q '"step":"team_exec","ok":false,"seconds":[0-9]*,"error":"team machine unreachable"' <<<"$out" && [ "$(grep -c '"ok":false' <<<"$out")" = 1 ] || { echo "team_exec: $out"; exit 1; }
# Every configured edge is fetched directly; one that does not answer fails the edges step only.
out=$(CANARY_WS_HOLD=2 CANARY_WS_INTERVAL=1 CANARY_EDGES="127.0.0.1" "$here/probe.sh") || { echo "edges run failed: $out"; exit 1; }
grep -q '"step":"edges","ok":true' <<<"$out" || { echo "edges step missing: $out"; exit 1; }
# With an edge configured, a WebSocket is held through it to the temporary's echo; its verdict comes last.
grep -q '"step":"ws_127.0.0.1","ok":true' <<<"$(tail -n 1 <<<"$out")" || { echo "ws step missing: $out"; exit 1; }
# One step per edge address: an edge that does not answer fails its own hold only, with the evidence.
start=$SECONDS
out=$(CANARY_WS_HOLD=2 CANARY_WS_INTERVAL=1 PROBE_STEPS="temporary ws_127.0.0.1 ws_127.0.0.2" FAKE_TEMPORARY_HOST=edge.test CANARY_EDGES="127.0.0.1 127.0.0.2" "$here/probe.sh") && { echo "dead ws edge passed: $out"; exit 1; }
python3 - "$out" <<'CHECK' || { echo "per-edge ws: $out"; exit 1; }
import json, sys
steps = {s["step"]: s for s in map(json.loads, sys.argv[1].splitlines())}
assert steps["ws_127.0.0.1"]["ok"] and not steps["ws_127.0.0.2"]["ok"], steps
bad = steps["ws_127.0.0.2"]
assert "recovered" not in bad and "ws-connect-failed close_code=none" in bad["error"] and "last_echo=never" in bad["error"], bad
[e] = bad["evidence"]
assert e["edge"] == "127.0.0.2" and e["utc"].endswith("Z") and (e["close_code"], e["last_echo_utc"], e["reference"]) == (None, None, ""), e
CHECK
# Each edge address must serve this run's own temporary tunnel, one step per address: here edge.test reaches the origin through 127.0.0.1
# but 127.0.0.2 refuses, so only that edge fails; the temporary tunnel step itself fails too because edge.test is not in DNS.
out=$(PROBE_STEPS="temporary edge_127.0.0.1 edge_127.0.0.2" FAKE_TEMPORARY_HOST=edge.test CANARY_EDGES="127.0.0.1 127.0.0.2" "$here/probe.sh") && { echo "dead edge passed: $out"; exit 1; }
grep -q '"step":"edge_127.0.0.1","ok":true' <<<"$out" && grep -q '"step":"edge_127.0.0.2","ok":false,"seconds":[0-9]*,"error":"edge 127.0.0.2:' <<<"$out" || { echo "per-edge temporary: $out"; exit 1; }
# Without a temporary tunnel there is no verdict on an edge (a lost canary machine must not read as every edge down).
out=$(PROBE_STEPS="temporary edge_127.0.0.1" CANARY_EDGES="127.0.0.1" PB=false "$here/probe.sh") && { echo "temporary without pb passed: $out"; exit 1; }
! grep -q '"step":"edge_' <<<"$out" || { echo "edge verdict without a temporary: $out"; exit 1; }
# A temporary tunnel made from B works the same way (database test host's vantage point has only B).
out=$(PROBE_STEPS="temporary edge_127.0.0.1" TEMPORARY_ON=B CANARY_EDGES="127.0.0.1" "$here/probe.sh") || { echo "B temporary run failed: $out"; exit 1; }
[ "$(grep -c '"ok":true' <<<"$out")" = 2 ] || { echo "B temporary: $out"; exit 1; }
# A vantage with only B (a ring node) serves the origin, reads the console and runs the team step on B: RUN_A is unusable there.
out=$(RUN_A=false TEMPORARY_ON=B PROBE_STEPS="origin console_reads team_exec" CANARY_TEAM=t CANARY_TEAM_MACHINE=c "$here/probe.sh") || { echo "B-only run failed: $out"; exit 1; }
[ "$(grep -c '"ok":true' <<<"$out")" = 3 ] || { echo "B-only steps: $out"; exit 1; }
# This host's own edge address is left out of the DNS addresses (a host cannot fetch its own public edge address): localhost has only that one.
out=$(PROBE_STEPS="origin tunnel" CANARY_TUNNEL_URL=http://localhost:$port "$here/probe.sh") || { echo "tunnel via localhost failed: $out"; exit 1; }
if out=$(PROBE_STEPS="origin tunnel" CANARY_SELF_EDGE=127.0.0.1 CANARY_TUNNEL_URL=http://localhost:$port "$here/probe.sh"); then echo "own edge address was fetched: $out"; exit 1; fi
grep -q 'no address for localhost' <<<"$out" || { echo "own edge exclusion: $out"; exit 1; }
# A step list runs only those steps, and the tunnel URL is not needed when the tunnel step is not wanted.
out=$(PROBE_STEPS="exec_a_to_b exec_b_to_a" CANARY_TUNNEL_URL= "$here/probe.sh") || { echo "step list run failed: $out"; exit 1; }
[ "$(grep -c '"ok":true' <<<"$out")" = 2 ] && [ "$(grep -c '"step"' <<<"$out")" = 2 ] || { echo "step list: $out"; exit 1; }
# Steps driven from B run only when named, and pass with the same fake machines.
out=$(PROBE_STEPS="exec_b_to_a ssh_b_to_a send_b_to_a api_auth_b" CANARY_TUNNEL_URL= "$here/probe.sh") || { echo "B-driven run failed: $out"; exit 1; }
[ "$(grep -c '"ok":true' <<<"$out")" = 4 ] || { echo "B-driven steps: $out"; exit 1; }
# A send from B removes what it delivered, and canary marker files older than 5 minutes (a killed run's leftovers) by exact
# name pattern only: a young marker file (another run's) and every other file stay.
inbox=$d/home/Downloads/Paperboat
touch -d '10 minutes ago' "$inbox/canary-1700000000-123.txt"; touch "$inbox/canary-9999999999-456.txt" "$inbox/canary-notes.txt" "$inbox/report.txt"
out=$(PROBE_STEPS="send_b_to_a send_a_to_b env_b_to_a" CANARY_TUNNEL_URL= "$here/probe.sh") || { echo "send cleanup run failed: $out"; exit 1; }
[ "$(grep -c '"ok":true' <<<"$out")" = 3 ] || { echo "send cleanup steps: $out"; exit 1; }
[ "$(ls "$inbox" | tr '\n' ' ')" = "canary-9999999999-456.txt canary-notes.txt report.txt " ] || { echo "Inbox after sends: $(ls "$inbox")"; exit 1; }
rm "$inbox"/*
# A value that did not reach B's target fails env_b_to_a only, and the error names the pair.
if out=$(PROBE_STEPS="env_b_to_a" CANARY_ENV_VALUE=other "$here/probe.sh"); then echo "wrong ENV value passed from B: $out"; exit 1; fi
grep -q '"step":"env_b_to_a","ok":false,"seconds":[0-9]*,"error":"b -> a: CANARY_T did not arrive on a' <<<"$out" && ! grep -q other <<<"$out" || { echo "env_b_to_a: $out"; exit 1; }
# A step that fails without writing to stderr (here the temporary tunnel command exits 1 silently) still records why.
out=$(FAKE_TEMPORARY_FAIL=1 PROBE_STEPS=temporary CANARY_TUNNEL_URL= "$here/probe.sh") && { echo "silent failure passed: $out"; exit 1; }
grep -q '"step":"temporary","ok":false,"seconds":[0-9]*,"error":"exit 1 with no output' <<<"$out" || { echo "silent failure has no error: $out"; exit 1; }
# The first visit decides: an edge that answers 404 once and then serves the temporary tunnel fails both temporary tunnel steps, says how
# long it took to recover, and keeps the evidence without any credential.
edge_port=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
cat >"$d/edge.py" <<'EDGE'
import http.server, sys, urllib.request
port, state, fails = int(sys.argv[1]), sys.argv[2], int(sys.argv[3])
class H(http.server.BaseHTTPRequestHandler):
    seen = 0
    def log_message(self, *a): pass
    def do_GET(self):
        H.seen += 1
        if H.seen <= fails:
            self.send_response(404)
            for k, v in [("X-Paperboat-Reference", "support_11111111-2222-4333-8444-555555555555"),
                         ("Set-Cookie", "sid=COOKIESECRET"), ("Authorization", "Bearer HEADERSECRET"),
                         ("X-Api-Token", "TOKENSECRET"), ("Location", "https://x.test/cb?code=QUERYSECRET")]:
                self.send_header(k, v)
            self.end_headers()
            self.wfile.write(b'Page not found {"access_token":"BODYSECRET"} ' + b"x " * 600)
            return
        origin = open(state + "/origin-port").read().strip()
        body = urllib.request.urlopen("http://127.0.0.1:%s/" % origin).read()
        self.send_response(200); self.end_headers(); self.wfile.write(body)
http.server.ThreadingHTTPServer(("127.0.0.1", port), H).serve_forever()
EDGE
flaky() { # failures: starts an edge that fails its first N requests
  [ -z "${edge:-}" ] || { kill "$edge"; wait "$edge" 2>/dev/null || true; }
  python3 "$d/edge.py" "$edge_port" "$d" "$1" & edge=$!
  for _ in $(seq 50); do (exec 3<>"/dev/tcp/127.0.0.1/$edge_port") 2>/dev/null && return 0; sleep 0.1; done
  echo "fake edge did not start"; exit 1
}
trap 'kill $server $api ${edge:-}; rm -rf "$d"' EXIT
flaky 1
out=$(FAKE_EDGE_PORT=$edge_port PROBE_STEPS="temporary edge_127.0.0.1" CANARY_EDGES=127.0.0.1 "$here/probe.sh") && { echo "first-visit 404 passed: $out"; exit 1; }
python3 - "$out" <<'CHECK' || { echo "first-attempt evidence: $out"; exit 1; }
import json, re, sys
steps = [json.loads(l) for l in sys.argv[1].splitlines()]
assert [(s["step"], s["ok"], s.get("recovered")) for s in steps] == [("temporary", False, True), ("edge_127.0.0.1", False, True)]
ref = "support_11111111-2222-4333-8444-555555555555"
for s in steps:
    assert re.search(r"first_attempt=404 .*, ok after \d+\.\d s", s["error"]), s["error"]
    [e] = s["evidence"]
    assert (e["status"], e["edge"], e["served_by"], e["reference"]) == (404, "127.0.0.1", "127.0.0.1", ref), e
    assert e["utc"].endswith("Z") and e["headers"][0].startswith("HTTP/") and e["body"].startswith("Page not found")
    assert len(e["body"].encode()) <= 512 and s["references"] == [ref]
assert "SECRET" not in sys.argv[1] and not re.search(r"(?i)set-cookie|authorization:|x-api-token", sys.argv[1])
CHECK
# An edge that never serves is not "recovered".
flaky 1000
out=$(FAKE_EDGE_PORT=$edge_port PROBE_STEPS="temporary edge_127.0.0.1" CANARY_EDGES=127.0.0.1 "$here/probe.sh") && { echo "dead temporary passed: $out"; exit 1; }
grep -q 'still failing after' <<<"$out" && ! grep -q '"recovered"\|SECRET' <<<"$out" && [ "$(grep -c '"ok":false' <<<"$out")" = 2 ] || { echo "dead temporary: $out"; exit 1; }
# A hold that is dropped part way fails its ws step with the close code, support reference and last echo time. The edge
# here relays to the real temporary tunnel origin and ends the WebSocket after the first echo.
cat >"$d/cut.py" <<'CUT'
import socket, struct, sys, threading
port, state = int(sys.argv[1]), sys.argv[2]
def serve(c):
    request = c.recv(65536)
    o = socket.create_connection(("127.0.0.1", int(open(state + "/origin-port").read())))
    o.sendall(request)
    ws = b"GET /ws " in request
    def up():
        try:
            while data := c.recv(65536): o.sendall(data)
        except OSError: pass
    threading.Thread(target=up, daemon=True).start()
    seen = b""
    while data := o.recv(65536):
        if ws and b"\r\n\r\n" not in seen:
            data = data.replace(b"\r\n\r\n", b"\r\nX-Paperboat-Reference: support_11111111-2222-4333-8444-555555555555\r\n\r\n", 1)
        c.sendall(data); seen += data
        if ws and seen.partition(b"\r\n\r\n")[2]:
            reason = struct.pack("!H", 1001) + b"going away"
            c.sendall(bytes([0x88, len(reason)]) + reason); break
    c.close(); o.close()
s = socket.create_server(("127.0.0.1", port))
while True:
    threading.Thread(target=serve, args=(s.accept()[0],), daemon=True).start()
CUT
kill "$edge"; wait "$edge" 2>/dev/null || true
python3 "$d/cut.py" "$edge_port" "$d" & edge=$!
for _ in $(seq 50); do (exec 3<>"/dev/tcp/127.0.0.1/$edge_port") 2>/dev/null && break; sleep 0.1; done
out=$(CANARY_WS_HOLD=3 CANARY_WS_INTERVAL=1 FAKE_EDGE_PORT=$edge_port PROBE_STEPS="temporary edge_127.0.0.1 ws_127.0.0.1" CANARY_EDGES=127.0.0.1 "$here/probe.sh") && { echo "dropped ws passed: $out"; exit 1; }
python3 - "$out" <<'CHECK' || { echo "dropped ws: $out"; exit 1; }
import json, re, sys
steps = [json.loads(l) for l in sys.argv[1].splitlines()]
assert [(s["step"], s["ok"]) for s in steps] == [("temporary", True), ("edge_127.0.0.1", True), ("ws_127.0.0.1", False)], steps
s, ref = steps[-1], "support_11111111-2222-4333-8444-555555555555"
assert re.search(r"edge 127\.0\.0\.1: ws-close-1001 close_code=1001 .*echoed 1/1, last_echo=\S+Z ref=" + ref, s["error"]), s["error"]
[e] = s["evidence"]
assert (e["edge"], e["close_code"], e["reference"], e["echoed"], e["body"]) == ("127.0.0.1", 1001, ref, 1, "going away"), e
assert e["utc"].endswith("Z") and e["last_echo_utc"].endswith("Z") and s["references"] == [ref]
CHECK
# A failed pb command keeps its support reference even when later output pushes it out of the kept tail.
cat >"$d/bin/pb-ref" <<'REF'
#!/usr/bin/env bash
echo 'failed. Support reference: support_aaaaaaaa-2222-4333-8444-555555555555.' >&2; printf 'trailing line %s\n' $(seq 80) >&2; exit 1
REF
chmod +x "$d/bin/pb-ref"
out=$(PB=pb-ref PROBE_STEPS=exec_a_to_b "$here/probe.sh") && { echo "failing pb passed: $out"; exit 1; }
grep -q '"references":\["support_aaaaaaaa-2222-4333-8444-555555555555"\]' <<<"$out" && grep -q '"utc":"' <<<"$out" || { echo "pb reference: $out"; exit 1; }
echo "probe self-check ok"
