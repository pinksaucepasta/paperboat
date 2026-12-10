#!/usr/bin/env python3
"""F21-166: 32 concurrent `pb exec` from one machine to one peer over the network, each running `sleep 20`.

Run against throwaway containers on --host (never prod) from the orchestrating host:
  exec_scale.py --host tester@docker-host.example.test [--count 32] [--sleep 20] [--budget 30]
rel-sco-a starts COUNT execs at once to rel-sco-b (containers from control_outage.py setup); each must exit 0 within
sleep + (budget - sleep) seconds. The result JSON has the start spread, the slowest and median times and every failure.

A Windows peer (F21-166, W): --client-ct win-stg-l --target-name win-stg-w2 --windows: the same from the container --client-ct to the
Windows machine --target-name, each exec running `ping -n SLEEP+1 127.0.0.1` (cmd.exe has no sleep).
"""
from results_dir import results_dir
import argparse, base64, json, sys, time
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import control_outage as c  # noqa: E402

WORKER = r'''
import json, subprocess, sys, threading, time
count, sleep_s, target = int(sys.argv[1]), sys.argv[2], sys.argv[3]
server = ["--server", sys.argv[4]] if len(sys.argv) > 4 else []
windows = len(sys.argv) > 4 and sys.argv[4] == "windows"
rows = [None] * count
def run(i):
    start = time.time()
    done = subprocess.run(["/usr/local/bin/pb", *server, "exec", target, "--", *(["cmd", "/c", "ping", "-n", str(int(sleep_s) + 1), "127.0.0.1"] if windows else ["sleep", sleep_s])], capture_output=True, text=True, timeout=300)
    rows[i] = {"i": i, "seconds": round(time.time() - start, 2), "rc": done.returncode, "tail": (done.stdout + done.stderr).strip()[-160:]}
gate = threading.Barrier(count)
def go(i):
    gate.wait()
    run(i)
threads = [threading.Thread(target=go, args=(i,)) for i in range(count)]
[t.start() for t in threads]; [t.join() for t in threads]
print(json.dumps(rows))
'''


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--host", help="the Docker host running the client container (not needed with --client-ssh)")
    parser.add_argument("--count", type=int, default=32)
    parser.add_argument("--sleep", type=int, default=20)
    parser.add_argument("--budget", type=float, default=30.0, help="seconds each exec may take in all")
    parser.add_argument("--windows", action="store_true", help="the target is a Windows machine")
    parser.add_argument("--client-ct", default=c.NAMES["a"], help="the container whose pb starts the execs")
    parser.add_argument("--client-ssh", help="a macOS host (ssh) whose pb starts the execs instead of a container")
    parser.add_argument("--target-name", default=c.NAMES["b"], help="the machine every exec runs on (a container or a Mac)")
    parser.add_argument("--server", default="", help="the control plane URL the client pb must talk to when its config names another one")
    args = parser.parse_args()
    if not args.host and not args.client_ssh:
        parser.error("pass --host (the Docker host running the client container) or --client-ssh")
    encoded = base64.b64encode(WORKER.encode()).decode()
    if args.client_ssh:  # the worker runs in the Mac's home, where /usr/local/bin/pb is the installed pb
        rc, out = c.host_run(args.client_ssh, f"cd ~ && echo {encoded} | base64 -d > /tmp/exec_scale_worker.py && python3 /tmp/exec_scale_worker.py {args.count} {args.sleep} {args.target_name}{' windows' if args.windows else ''}", 430)
    else:
        c.in_ct(args.host, args.client_ct, f"echo {encoded} | base64 -d > /tmp/exec_scale_worker.py", 30)
        rc, out = c.in_ct(args.host, args.client_ct, f"python3 /tmp/exec_scale_worker.py {args.count} {args.sleep} {args.target_name}{' windows' if args.windows else ''}", 400)
    try:
        rows = json.loads(out.strip().splitlines()[-1])
    except (ValueError, IndexError):
        print(json.dumps({"check": "exec-scale", "status": "FAIL", "detail": out[-300:]}))
        sys.exit(1)
    times = sorted(r["seconds"] for r in rows)
    failed = [r for r in rows if r["rc"] != 0]
    slow = [r for r in rows if r["seconds"] > args.budget]
    result = {"check": "exec-scale", "client": args.client_ssh or args.client_ct, "target": args.target_name, "count": args.count, "sleep_s": args.sleep, "budget_s": args.budget,
              "fastest_s": times[0], "median_s": times[len(times) // 2], "slowest_s": times[-1],
              "failed": [{"i": r["i"], "rc": r["rc"], "tail": r["tail"]} for r in failed][:8], "over_budget": len(slow),
              "status": "PASS" if not failed and not slow else "FAIL"}
    out_dir = results_dir(__file__)
    out_dir.mkdir(exist_ok=True)
    (out_dir / f"exec-scale-{time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())}.json").write_text(json.dumps({**result, "rows": rows}, indent=1) + "\n")
    print(json.dumps(result))
    sys.exit(0 if result["status"] == "PASS" else 1)


if __name__ == "__main__":
    main()
