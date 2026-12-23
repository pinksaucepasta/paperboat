#!/usr/bin/env python3
"""How long a link takes to work, to stop and to come back, for `pb preview` and `pb tunnel create`.

  link_timing.py --edge ADDRESS [--edge ADDRESS ...] [--cacert FILE] [--runs N] [--restart COMMAND]

Run it on the machine that owns the links, against a throwaway account that has no other use for them: it creates and
removes N of each kind and restarts Paperboat N times. Every edge is asked directly by address, over a new connection
about seven times a second whether or not the last one was answered. It prints one JSON line per run, then a summary
with median and p95 in seconds.

  returns   the command printed the link
  serves    every edge has answered with the app's page
  stops     the last page any edge still gave arrived this long after `pb preview stop` / `pb tunnel delete` began
  gap       the longest time between two answers of an edge around a restart of Paperboat (0.2 is no gap)
  back      that gap's end, counted from the start of the restart command

CI, on the whole stack with one edge: tools/circle-test.sh e2e -run '^TestE2ELinkTiming$' (10 runs; start several for more)."""
import argparse, concurrent.futures, functools, http.server, itertools, json, random, re, shlex, socket, ssl, statistics, subprocess, tempfile, threading, time, uuid
from pathlib import Path

EVERY = 0.15   # seconds between two requests for one link to one edge; an edge refuses an address over 20 new connections a second
QUIET = 3.0    # an edge that has not answered (or failed) for this long has stopped (or is back)
BOUND = 120.0  # a link that takes longer than this fails the run


def pb(*args):
    done = subprocess.run(["pb", *args], capture_output=True, text=True, timeout=BOUND)
    if done.returncode:
        raise RuntimeError(f"pb {' '.join(args)}: {(done.stdout + done.stderr)[-400:]}")
    return json.loads(done.stdout)


class Watch:
    """Asks one edge for one link until closed; samples are (request began, answer complete or failed, got the page)."""

    def __init__(self, edge, host, marker, context):
        self.edge, self.host, self.marker, self.context = edge, host, marker.encode(), context
        self.samples, self.limited, self.done = [], False, threading.Event()
        self.thread = threading.Thread(target=self.run, daemon=True)
        self.thread.start()

    def ask(self):
        address, _, port = self.edge.partition(":")
        try:
            with socket.create_connection((address, int(port or 443)), 3) as raw, self.context.wrap_socket(raw, server_hostname=self.host) as tls:
                tls.sendall(f"GET / HTTP/1.1\r\nHost: {self.host}\r\nUser-Agent: link-timing\r\nConnection: close\r\n\r\n".encode())
                answer = b""
                while part := tls.recv(65536):
                    answer += part
        except OSError:
            return False
        status = answer.split(b" ", 2)[1:2]
        self.limited |= status == [b"429"]
        return status == [b"200"] and self.marker in answer

    def visit(self):
        began = time.monotonic()
        ok = self.ask()
        self.samples.append((began, time.monotonic(), ok))

    def run(self):
        with concurrent.futures.ThreadPoolExecutor(64) as visitors:
            while not self.done.wait(EVERY):
                visitors.submit(self.visit)

    def close(self):
        self.done.set()
        self.thread.join()
        if self.limited:
            raise RuntimeError(f"edge {self.edge} rate limited this check: its times are not the link's")


def first_answer(samples):
    return min((ended for _, ended, ok in samples if ok), default=None)


def last_answer(samples):
    return max((ended for _, ended, ok in samples if ok), default=0)


def longest_gap(samples):
    """(start, end) of the longest time between two answers: refused visits and ones an edge holds both count."""
    return max(itertools.pairwise(sorted(ended for _, ended, ok in samples if ok)), key=lambda gap: gap[1] - gap[0])


def wait(check, what):
    deadline = time.monotonic() + BOUND
    while not check():
        if time.monotonic() > deadline:
            raise RuntimeError(f"not within {BOUND:.0f} s: {what}")
        time.sleep(0.02)


class Link:
    def __init__(self, kind, port, edges, marker, context):
        self.kind, self.watches = kind, []
        self.name = "timing-" + uuid.uuid4().hex[:8]
        began = time.monotonic()
        if kind == "preview":
            answer = pb("preview", str(port), "--background", "--public", "--ttl", "2h", "--json")
        else:
            answer = pb("tunnel", "create", self.name, "--from", f"http://127.0.0.1:{port}", "--public", "--json")["tunnel"]
        self.times = {f"{kind}_returns": time.monotonic() - began}
        self.id = answer["id"]
        try:
            address = answer.get("endpoint") or answer["stable_endpoint"]
            host = re.sub(r"^https://|/.*$", "", address)
            self.watches = [Watch(edge, host, marker, context) for edge in edges]
            wait(lambda: all(first_answer(w.samples) for w in self.watches), f"every edge serves the {kind}")
            self.times[f"{kind}_serves"] = max(first_answer(w.samples) for w in self.watches) - began
        except BaseException:
            for watch in self.watches:
                watch.done.set()
            self.remove()
            raise

    def remove(self):
        pb(*(["preview", "stop", self.id] if self.kind == "preview" else ["tunnel", "delete", self.name, "--yes"]), "--json")

    def stop(self):
        began = time.monotonic()
        self.remove()
        wait(lambda: all(time.monotonic() - max(last_answer(w.samples), began) > QUIET for w in self.watches), f"every edge stops the {self.kind}")
        for watch in self.watches:
            watch.close()
        self.times[f"{self.kind}_stops"] = max(0, max(last_answer(w.samples) for w in self.watches) - began)
        return self.times


def restart(links, command):
    marks = {watch: len(watch.samples) for link in links for watch in link.watches}
    began = time.monotonic()
    subprocess.run(shlex.split(command), check=True, timeout=BOUND)
    # Settled: every visit of the last QUIET seconds got the page, and the links had the time to drop first.
    settled = lambda watch: time.monotonic() - began > 10 and time.monotonic() - last_answer(watch.samples) < QUIET and all(
        ok for _, ended, ok in list(watch.samples) if ended > time.monotonic() - QUIET)
    wait(lambda: all(settled(watch) for watch in marks), "every edge serves both links after the restart")
    times = {}
    for link in links:
        gaps = [longest_gap(w.samples[marks[w]:]) for w in link.watches]
        times[f"{link.kind}_restart_gap"] = max(end - start for start, end in gaps)
        times[f"{link.kind}_restart_back"] = max(end for _, end in gaps) - began
    return times


def summary(runs):
    out = {}
    for name in dict.fromkeys(name for run in runs for name in run):
        values = sorted(run[name] for run in runs if name in run)
        p95 = statistics.quantiles(values, n=20, method="inclusive")[-1] if len(values) > 1 else values[0]
        out[name] = {"runs": len(values), "median": round(statistics.median(values), 2), "p95": round(p95, 2), "max": round(values[-1], 2)}
    return out


def self_check():
    samples = [(0, 1, True), (1, 2, True), (2, 3, False), (3, 9, True), (4, 9.5, True), (5, 6, False)]
    assert longest_gap(samples) == (2, 9) and first_answer(samples[2:]) == 9 and last_answer(samples) == 9.5
    assert first_answer([(0, 1, False)]) is None and last_answer([(0, 1, False)]) == 0
    assert summary([{"a": 1.0}, {"a": 3.0}])["a"]["median"] == 2.0


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--edge", action="append", required=True)
    parser.add_argument("--cacert")
    parser.add_argument("--runs", type=int, default=30)
    parser.add_argument("--restart", default="sudo systemctl restart paperboatd")
    options = parser.parse_args()
    self_check()
    context = ssl.create_default_context(cafile=options.cacert)
    marker, runs = "link-timing-" + uuid.uuid4().hex, []

    def record(times):
        runs.append(times)
        print(json.dumps({name: round(value, 3) for name, value in times.items()}), flush=True)

    with tempfile.TemporaryDirectory() as directory:
        (Path(directory) / "index.html").write_text(marker)
        quiet = type("Quiet", (http.server.SimpleHTTPRequestHandler,), {"log_message": lambda *_: None})
        origin = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(quiet, directory=directory))
        threading.Thread(target=origin.serve_forever, daemon=True).start()
        make = lambda kind: Link(kind, origin.server_port, options.edge, marker, context)
        for _ in range(options.runs):
            for kind in ("preview", "tunnel"):
                time.sleep(random.uniform(0, 5))  # edges also work on a 5 s tick: meet it at every phase
                record(make(kind).stop())
        links = []
        try:
            for kind in ("preview", "tunnel"):
                links.append(make(kind))
            for _ in range(options.runs):
                record(restart(links, options.restart))
        finally:
            for link in links:
                link.stop()
    print(json.dumps({"summary": summary(runs)}))


if __name__ == "__main__":
    main()
