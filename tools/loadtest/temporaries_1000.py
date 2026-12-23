#!/usr/bin/env python3
"""F21-168: create N managed temporary tunnels with the real `pb` CLI, P at a time, against one tiny origin, then delete them.

  temporaries_1000.py create N P PORT   create N temporary tunnels (ttl 3h); prints one JSON line per result and a summary
  temporaries_1000.py tunnels N P PORT  create N durable http tunnels named f21168-t<i> instead (same counting)
  temporaries_1000.py tunnels-delete P N   delete tunnels f21168-t0..N-1 (parallel P)
  temporaries_1000.py total             the server's temporary tunnel count from one list request
  temporaries_1000.py delete P          delete every live temporary tunnel of the account (parallel P)

Run it on the machine that owns the temporary tunnels (e.g. inside a staging container); sampling the server is the caller's job.
Nothing is retried: the first error of each kind is kept with its support reference."""
import concurrent.futures, json, subprocess, sys, time

PB = "pb"


def run(args, timeout=120):
    return subprocess.run([PB, *args], capture_output=True, text=True, timeout=timeout)


def create(port, tunnel=None):
    started = time.time()
    args = ["tunnel", "create", tunnel, "--from", f"http://127.0.0.1:{port}", "--json"] if tunnel else ["preview", str(port), "--background", "--ttl", "3h", "--json"]
    try:
        done = run(args)
    except subprocess.TimeoutExpired:  # a create that never returned is a result, not a crash
        return {"ok": False, "took": round(time.time() - started, 2), "code": "cli_timeout_120s"}
    took = round(time.time() - started, 2)
    try:
        body = json.loads(done.stdout)
    except ValueError:
        return {"ok": False, "took": took, "rc": done.returncode, "error": (done.stdout + done.stderr)[-300:]}
    if body.get("ok") is False:
        error = body.get("error", {})
        return {"ok": False, "took": took, "code": error.get("code"), "support": error.get("support_reference"), "message": error.get("message", "")[:200]}
    return {"ok": True, "took": took, "id": body.get("id") or (body.get("tunnel") or {}).get("id"), "state": (body.get("lease") or {}).get("state"), "edge_state": (body.get("lease") or {}).get("edge_state")}


def delete_tunnel(i):
    """pb tunnel delete needs --yes when it cannot ask on a terminal."""
    return run(["tunnel", "delete", f"f21168-t{i}", "--yes"]).returncode


def pages(state=None):
    """Every page of `pb preview list` (200 each); yields (temporary tunnels, server total)."""
    cursor = None
    while True:
        args = ["preview", "list", "--json", "--limit", "200"] + (["--state", state] if state else []) + (["--cursor", cursor] if cursor else [])
        page = json.loads(run(args, timeout=300).stdout)
        rows = page.get("items") or []
        yield rows, page.get("total", len(rows))
        cursor = page.get("next_cursor")
        if not cursor:
            return


def live_ids():
    return [row["id"] for rows, _ in pages() for row in rows if row["state"] not in ("stopped", "expired")]


def total():
    """The server's count of temporary tunnels in one request."""
    return json.loads(run(["preview", "list", "--json", "--limit", "1"]).stdout).get("total")


def main():
    mode = sys.argv[1]
    if mode == "create":
        n, parallel, port = int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4])
        started = time.time()
        results = []
        with concurrent.futures.ThreadPoolExecutor(parallel) as pool:
            for result in pool.map(lambda _: create(port), range(n)):
                results.append(result)
                print(json.dumps(result), flush=True)
        ok = [r for r in results if r["ok"]]
        codes = {}
        for r in results:
            if not r["ok"]:
                codes[r.get("code") or "unparsed"] = codes.get(r.get("code") or "unparsed", 0) + 1
        print(json.dumps({"summary": True, "requested": n, "created": len(ok), "failed": n - len(ok), "failed_by_code": codes, "seconds": round(time.time() - started, 1),
                          "per_second": round(len(ok) / max(time.time() - started, 1), 2)}))
    elif mode == "tunnels":
        n, parallel, port = int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4])
        started = time.time()
        results = []
        with concurrent.futures.ThreadPoolExecutor(parallel) as pool:
            for result in pool.map(lambda i: create(port, f"f21168-t{i}"), range(n)):
                results.append(result)
                print(json.dumps(result), flush=True)
        codes = {}
        for r in results:
            if not r["ok"]:
                codes[r.get("code") or "unparsed"] = codes.get(r.get("code") or "unparsed", 0) + 1
        print(json.dumps({"summary": True, "requested": n, "created": sum(r["ok"] for r in results), "failed_by_code": codes, "seconds": round(time.time() - started, 1)}))
    elif mode == "tunnels-delete":
        parallel, n = int(sys.argv[2]), int(sys.argv[3])
        with concurrent.futures.ThreadPoolExecutor(parallel) as pool:
            failed = [i for i, rc in zip(range(n), pool.map(delete_tunnel, range(n))) if rc]
        print(json.dumps({"deleted": n - len(failed), "failed": failed[:5]}))
    elif mode == "total":
        print(total())
    elif mode == "delete":
        parallel = int(sys.argv[2])
        ids = live_ids()
        with concurrent.futures.ThreadPoolExecutor(parallel) as pool:
            failed = [i for i, done in zip(ids, pool.map(lambda i: run(["preview", "delete", i]).returncode, ids)) if done]
        print(json.dumps({"deleted": len(ids) - len(failed), "failed": failed[:5], "live_after": len(live_ids())}))
    else:
        sys.exit(__doc__)


main()
