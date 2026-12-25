#!/usr/bin/env python3
"""Direct checks of production for a deploy, run by the machine that deploys (release.py, gated-deploy.py): no canary and no probe
device takes part. They reuse the status probe's checks (tools/probe/status_report.py):
  - the configured pages (the API's readiness, a public read, the console, the release metadata);
  - every managed relay, asked at its own address: the key the database names for it, and the relay's own answer;
  - every managed edge, asked at its own address for `edge_check_url`: a public certificate and the page the edge serves for it.
    With a name nobody has published that is the edge's own "Page not found", so no machine stands behind this check.
A check is red only when it fails in every one of TRIES rounds, about a minute: one lost packet never rolls a deploy back.

  direct_checks.py <release.json>     prints one line per red check; exit 1 when there is one
Its config is the "direct_checks" object of release.json (release.example.json), beside the "sql" command both read the database with."""
import json, re, subprocess, sys, time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tools/probe"))
import status_report  # noqa: E402

TRIES, WAIT = 4, 20  # rounds, and the seconds between them
NODES = ("select coalesce(json_agg(json_build_object('id', n.endpoint_host, 'role', role, 'host', n.endpoint_host, 'tcp_port', n.endpoint_tcp_port, "
         "'pin', 'sha256//' || encode(n.tls_spki_sha256, 'base64'))), '[]') "
         "from paperboat.managed_node_authority m join paperboat.control_tunnel_nodes n on n.id = m.node_id "
         "join paperboat.operator_regions r on r.id = m.region_id and r.enabled cross join lateral unnest(n.roles) as role "
         "where m.retired_at is null and role in ('edge','relay') and n.endpoint_host is not null;")
SERVER_5XX = ("select count(*) from paperboat.support_report_groups where last_seen >= '{since}' and http_status >= 500 "
              "and code <> 'edge_error_page' and stage <> 'http_unreported';")  # check-edges.sh's server5xx


def query(command, sql):
    """(exit status, output) of one read-only query through the configured psql command."""
    try:
        done = subprocess.run(["sh", "-c", command], input=sql, capture_output=True, text=True, timeout=30)
        return done.returncode, (done.stdout if done.returncode == 0 else done.stdout + done.stderr)
    except subprocess.TimeoutExpired:
        return 124, "the database query timed out"


def round_of(cfg, query=query):
    """{check: why} of one round. The nodes are read each time, so a node enrolled during the deploy is checked too."""
    rc, out = query(cfg["sql"], NODES)
    try:
        nodes = [n for n in json.loads(out) if status_report.well_formed_node(n)] if rc == 0 else []
    except ValueError:
        nodes = []
    found = {f["unit"]: f["error"] for f in status_report.check_only({**cfg["direct_checks"], "vantage": "direct", "nodes": nodes})}
    if not nodes:  # an empty list would pass every node unseen
        found.setdefault("nodes", f"the managed nodes could not be read from the database (exit {rc}): {out.strip()[-150:]}")
    return found


def failures(cfg, run=round_of, sleep=time.sleep):
    """{check: why} of the checks that failed in every round. A round without this machine's own internet judges nothing."""
    red = None
    for attempt in range(TRIES):
        if attempt:
            sleep(WAIT)
        now = run(cfg)
        if "internet" in now:
            offline = now
            continue
        red = now if red is None else {check: why for check, why in now.items() if check in red}
        if not red:
            return {}
    return offline if red is None else red


def server_errors(cfg, since, query=query, sleep=time.sleep):
    """Why the server's 5xx count since `since` is red, or "". A count is final; only a read that fails is retried."""
    for attempt in range(TRIES):
        if attempt:
            sleep(WAIT)
        rc, out = query(cfg["sql"], SERVER_5XX.format(since=since))
        if rc == 0 and re.fullmatch(r"\d+", out.strip()):
            return "" if int(out) == 0 else f"server 5xx since {since}: {out.strip()}"
    return f"server 5xx since {since} could not be read: {out.strip()[-200:] or f'exit {rc}'}"


if __name__ == "__main__":
    red = failures(json.loads(Path(sys.argv[1]).expanduser().read_text()))
    print("\n".join(f"{check}: {why}" for check, why in red.items()))
    sys.exit(1 if red else 0)
