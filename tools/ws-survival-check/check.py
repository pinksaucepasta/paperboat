#!/usr/bin/env python3
"""A websocket through a real edge must survive an edge restart, and a dead carrier must not stall new requests.

Stack (as server/internal/app TestE2ECore builds it): the server (its TestE2EServe) on PostgreSQL, Pebble, the edge
and relay claimed as a self-hosted installation, and one `pb` machine in a systemd container with its own network
namespace, publishing ws.py with `pb preview`. After the claim this script, not the installation supervisor, runs the
edge, so the restart is the install handover (edge/internal/handover): a second paperboat-edge on the same state
inherits the sockets and the first one drains and exits, as pbh does (helper/internal/containers/launcher.go).

Asserted:
  * one tunnel websocket held for the whole run, an echo every second, is kept across the edge restart: it stays open,
    or gets a clean close 1001 at the drain deadline (30 s). A drop without a close frame (1006) fails;
  * the replaced edge exits by that deadline;
  * after the restart, new HTTPS requests, new websockets and HTTP/3 requests work, also once only the replacement
    is left;
  * right after the machine's active carrier is killed, new HTTPS requests and new websockets succeed within 1 s.
    The held websocket may drop only if it was on that carrier (reported, not a failure).

Exit 0: all held. 1: an assertion failed (every one is listed). 2: the check did not run (setup, or no carrier found
to kill).
"""
import argparse
import atexit
import base64
import glob
import json
import os
import random
import re
import shutil
import signal
import socket
import ssl
import subprocess
import sys
import threading
import time
import traceback
import urllib.request

import ws

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
HOST = "e2e-server.example.test"
OPERATOR_SESSION, OPERATOR_CSRF = "e2e-operator-session", "e2e-operator-csrf"  # seeded by TestE2EServe
ECHO_PORT = 8765
BURST = 32 << 10  # bytes per message when traffic marks a carrier


class Invalid(Exception):
    pass


def run(*command, timeout=120, check=True, **options):
    result = subprocess.run(command, capture_output=True, text=True, timeout=timeout, **options)
    if check and result.returncode != 0:
        raise Invalid(f"{' '.join(command[:6])}...: exit {result.returncode}: {(result.stdout + result.stderr)[-3000:]}")
    return result.stdout


def wait_for(what, seconds, probe):
    deadline, last = time.monotonic() + seconds, None
    while time.monotonic() < deadline:
        try:
            value = probe()
            if value:
                return value
            last = value
        except Exception as error:  # every failure is retried until the deadline, then reported
            last = error
        time.sleep(1)
    raise Invalid(f"{what}: not within {seconds}s: {last}")


class Stack:
    def __init__(self, out, sha):
        self.out, self.sha = out, sha
        self.work = os.path.join(out, "work")
        os.makedirs(os.path.join(self.work, "release"), mode=0o700)
        os.makedirs(os.path.join(self.work, "bin"))
        self.id = os.urandom(4).hex()
        self.processes, self.containers, self.failures = {}, [], []
        self.log_file = open(os.path.join(out, "check.log"), "a", buffering=1)
        used = set()
        names = ["server", "internal", "postgres", "acme", "pebble", "listen", "tunnel_tcp", "tunnel_quic", "relay_tcp", "relay_quic"]
        self.ports = {}
        for name in names:
            while True:
                port = random.randrange(20000, 30000)
                if port not in used and free(port):
                    break
            used.add(port)
            self.ports[name] = port
        self.url = f"https://{HOST}:{self.ports['server']}"

    def log(self, line):
        line = f"{time.strftime('%H:%M:%S', time.gmtime())}Z {line}"
        print(line, flush=True)
        self.log_file.write(line + "\n")

    def path(self, *parts):
        return os.path.join(self.work, *parts)

    def start(self, name, command, env=None, cwd=None):
        log = open(os.path.join(self.out, name + ".log"), "ab")
        process = subprocess.Popen(command, stdout=log, stderr=subprocess.STDOUT, env={**os.environ, **(env or {})},
                                   cwd=cwd, start_new_session=True)
        self.processes[name] = process
        return process

    def stop(self, name, seconds=60):
        process = self.processes.pop(name, None)
        if process is None or process.poll() is not None:
            return
        process.send_signal(signal.SIGTERM)
        try:
            process.wait(seconds)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()

    def container(self, name, *args, command=()):
        full = f"wssc-{self.id}-{name}"
        self.containers.append(full)
        run("docker", "run", "-d", "--name", full, *args, *command, timeout=600)
        return full

    def prepare_host(self):
        for tool in ("docker", "go", "openssl"):
            if shutil.which(tool) is None:
                raise Invalid(f"{tool} is not installed on this host")
        run("sudo", "-n", "true")
        run("docker", "info")
        for port in (80, 443, 7278, 7279):
            if not free(port, privileged=True):
                raise Invalid(f"port {port} is in use: this host runs something else (or a killed run left an edge)")
        run("sudo", "-n", "sysctl", "-w", "net.ipv4.ip_unprivileged_port_start=80")
        run("sudo", "-n", "sh", "-c", f"printf '127.0.0.1 {HOST} # wssc-{self.id}\\n' >>/etc/hosts")
        atexit.register(lambda: subprocess.run(["sudo", "-n", "sed", "-i", f"/wssc-{self.id}/d", "/etc/hosts"]))
        self.gateway = run("docker", "network", "inspect", "bridge", "--format", "{{(index .IPAM.Config 0).Gateway}}").strip()

    def certificates(self):
        w = self.work
        run("openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes", "-days", "1",
            "-subj", "/CN=e2e-ca", "-addext", "keyUsage=critical,keyCertSign", "-keyout", f"{w}/ca.key", "-out", f"{w}/ca.pem")
        run("openssl", "ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", f"{w}/tls.key")
        run("openssl", "req", "-new", "-key", f"{w}/tls.key", "-subj", f"/CN={HOST}", "-out", f"{w}/tls.csr")
        with open(f"{w}/tls.ext", "w") as ext:
            ext.write(f"subjectAltName=DNS:{HOST},IP:{self.gateway}\nextendedKeyUsage=serverAuth\nkeyUsage=digitalSignature\n"
                      "basicConstraints=CA:FALSE\nauthorityKeyIdentifier=keyid\n")
        run("openssl", "x509", "-req", "-in", f"{w}/tls.csr", "-CA", f"{w}/ca.pem", "-CAkey", f"{w}/ca.key",
            "-CAcreateserial", "-days", "1", "-extfile", f"{w}/tls.ext", "-out", f"{w}/tls.pem")

    def build(self):
        info = "github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
        flags = " ".join(f"-X {info}.{k}={v}" for k, v in {
            "Version": "dev-e2e", "Commit": self.sha, "ProtocolVersion": "1",
            "DefaultServerURL": self.url, "DefaultReleaseURL": self.url}.items())
        env = {**os.environ, "CGO_ENABLED": "0", "GOOS": "linux"}
        for module, args in [
            ("cli", ["build", "-trimpath", "-ldflags", flags, "-o", self.path("pb"), "./cmd/pb"]),
            ("edge", ["build", "-trimpath", "-o", self.path("bin", "paperboat-edge"), "./cmd/paperboat-edge"]),
            ("relay", ["build", "-trimpath", "-o", self.path("bin", "paperboat-relay"), "./cmd/paperboat-relay"]),
            ("relay", ["test", "-c", "-o", self.path("selfhost-node.test"), "./selfhost"]),
            ("server", ["test", "-c", "-o", self.path("server.test"), "./internal/app"]),
            ("edge", ["build", "-trimpath", "-o", self.path("h3get"), os.path.join(HERE, "h3get.go")]),
        ]:
            self.log(f"build {module}: go {args[0]} {args[-1]}")
            run("go", *args, cwd=os.path.join(ROOT, module), env=env, timeout=1200)
        run("docker", "build", "--network=host", "-t", "paperboat-e2e-machine", "-f", "tools/e2e/machine.Dockerfile",
            "tools/e2e", cwd=ROOT, timeout=900)

    def backends(self):
        self.container("postgres", "-p", f"127.0.0.1:{self.ports['postgres']}:5432", "-e", "POSTGRES_PASSWORD=postgres",
                       "-e", "POSTGRES_DB=e2e_test", command=("postgres:17",))
        pebble = self.container("pebble", "-p", f"127.0.0.1:{self.ports['acme']}:14000",
                                "-p", f"127.0.0.1:{self.ports['pebble']}:15000", "-e", "PEBBLE_VA_ALWAYS_VALID=1",
                                "-e", "PEBBLE_VA_NOSLEEP=1", command=("ghcr.io/letsencrypt/pebble:2.7.0",))
        run("docker", "cp", f"{pebble}:/test/certs/pebble.minica.pem", self.path("pebble.pem"))

        def roots():
            context = ssl.create_default_context(cafile=self.path("pebble.pem"))
            with urllib.request.urlopen(f"https://localhost:{self.ports['pebble']}/roots/0", context=context, timeout=5) as r:
                return r.read()

        with open(self.path("pebble-roots.pem"), "wb") as f:
            f.write(wait_for("pebble", 60, roots))
        with open(self.path("server-roots.pem"), "wb") as f:
            for name in ("pebble.pem", "pebble-roots.pem", "ca.pem"):
                with open(self.path(name), "rb") as part:
                    f.write(part.read() + b"\n")
        postgres = self.containers[0]
        wait_for("postgres", 90, lambda: run("docker", "exec", postgres, "psql", "-h", "127.0.0.1", "-U", "postgres",
                                             "-d", "e2e_test", "-c", "select 1"))
        # CAA lookups get NXDOMAIN: no CAA record, so any issuer may issue.
        resolver = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        resolver.bind(("127.0.0.1", 0))
        threading.Thread(target=nxdomain, args=(resolver,), daemon=True).start()
        self.caa = "127.0.0.1:%d" % resolver.getsockname()[1]

    def server(self):
        mint = "e2e:" + base64.urlsafe_b64encode(os.urandom(32)).decode().rstrip("=")
        self.start("server", [self.path("server.test"), "-test.run", "^TestE2EServe$", "-test.v", "-test.timeout", "60m"],
                   cwd=os.path.join(ROOT, "server", "internal", "app"), env={
                       "PAPERBOAT_TEST_DATABASE_DSN":
                           f"postgres://postgres:postgres@127.0.0.1:{self.ports['postgres']}/e2e_test?sslmode=disable",
                       "PAPERBOAT_DATABASE_DSN": "",
                       "PAPERBOAT_E2E_DIR": self.work, "PAPERBOAT_E2E_MINT_KEY": mint, "PAPERBOAT_E2E_URL": self.url,
                       "PAPERBOAT_E2E_LISTEN": f"0.0.0.0:{self.ports['server']}",
                       "PAPERBOAT_E2E_INTERNAL": f"127.0.0.1:{self.ports['internal']}",
                       "PAPERBOAT_E2E_TLS_CERT": self.path("tls.pem"), "PAPERBOAT_E2E_TLS_KEY": self.path("tls.key"),
                       "PAPERBOAT_E2E_ACME_URL": f"https://localhost:{self.ports['acme']}/dir",
                       "PAPERBOAT_E2E_EDGE_CREDENTIAL": mint + "-edge-credential",
                       "PAPERBOAT_E2E_CAA_RESOLVER": self.caa, "PAPERBOAT_E2E_RELEASE_DIR": self.path("release"),
                       "SSL_CERT_FILE": self.path("server-roots.pem")})

        def ready():
            if self.processes["server"].poll() is not None:
                raise Invalid("server exited, see server.log")
            return os.path.exists(self.path("tokens.json")) and self.operator("GET", "/healthz") is not None

        wait_for("server", 180, ready)

    def operator(self, method, path, body=None, target=""):
        headers = {"Cookie": f"pb-operator-session={OPERATOR_SESSION}", "X-CSRF-Token": OPERATOR_CSRF,
                   "Content-Type": "application/json"}
        if method != "GET":
            headers |= {"Operator-Target": target, "Operator-Reason": "ws-survival-check",
                        "Idempotency-Key": "wssc-" + re.sub(r"[:.]", "-", target)}
        request = urllib.request.Request(self.url + path, data=body, headers=headers, method=method)
        context = ssl.create_default_context(cafile=self.path("ca.pem"))
        with urllib.request.urlopen(request, context=context, timeout=30) as response:
            return response.read()

    def components_ready(self):
        installations = json.loads(self.operator("GET", "/v1/admin/selfhost/installations"))["data"]["installations"]
        rows = [{k.lower(): v for k, v in row.items()} for row in installations]
        if len(rows) != 2 or not all(row.get("ready") for row in rows):
            raise Invalid(f"edge components: {rows}")
        return True

    def edge(self):
        config = {"name": "e2e-edge", "endpoint_host": self.gateway, "listen": f"{self.gateway}:{self.ports['listen']}",
                  "components": [
                      {"capability": c, "tcp_port": self.ports[p + "_tcp"], "quic_port": self.ports[p + "_quic"],
                       "region": "e2e", "failure_domain": "e2e"} for c, p in (("tunnel", "tunnel"), ("relay", "relay"))],
                  "preview_domain": "public.example.test", "tunnel_domain": "public.example.test",
                  "runtime_domain": "runtime.example.test", "control_ca": self.path("ca.pem")}
        self.start("supervisor", [self.path("selfhost-node.test"), "-test.run", "^TestE2ESelfhostNode$", "-test.v",
                                  "-test.timeout", "60m"], cwd=os.path.join(ROOT, "relay", "selfhost"), env={
            "PAPERBOAT_E2E_SELFHOST_DIR": self.path("edge"), "PAPERBOAT_E2E_SELFHOST_BINARIES": self.path("bin"),
            "PAPERBOAT_E2E_SELFHOST_CONFIG": json.dumps(config)})

        def claim():
            with open(self.path("edge", "claim.json")) as f:
                return json.load(f)

        claimed = wait_for("claim code", 60, claim)
        self.operator("POST", "/v1/admin/selfhost/enrollments",
                      json.dumps({"address": claimed["address"], "code": claimed["code"]}).encode(), claimed["address"])
        wait_for("claimed edge ready", 120, self.components_ready)
        # From here this script runs the components itself: the supervisor would restart the edge that a handover
        # ends and take the sockets back from the replacement.
        self.stop("supervisor")
        directories = {os.path.basename(os.path.dirname(p)): os.path.dirname(p)
                       for p in glob.glob(self.path("edge", "**", "runtime.args"), recursive=True)}
        if not {"tunnel", "relay"} <= directories.keys():
            raise Invalid(f"component directories: {directories}")
        self.tunnel_directory = directories["tunnel"]
        self.start("relay", [self.path("bin", "paperboat-relay"), "run", "--state-dir", directories["relay"]])
        self.start_edge("edge-1")
        wait_for("edge ready", 120, self.components_ready)

        def serves():
            if self.processes["edge-1"].poll() is not None:
                raise Invalid("edge exited, see edge-1.log")
            ws.connect((self.gateway, 443), "probe.runtime.example.test", self.path("pebble-roots.pem"), 3).close()
            return True

        wait_for("edge TLS", 60, serves)

    def start_edge(self, name):
        return self.start(name, [self.path("bin", "paperboat-edge"), "run", "--state-dir", self.tunnel_directory])

    # The machine.

    def in_machine(self, *command, user="root", check=True, timeout=120):
        return run("docker", "exec", "-u", user, "-e", "HOME=" + ("/home/pbt" if user == "pbt" else "/root"),
                   "-e", "XDG_RUNTIME_DIR=/run/user/1000", "-w", "/home/pbt", self.machine_container, *command,
                   check=check, timeout=timeout)

    def machine(self):
        self.machine_container = self.container(
            "machine", "--hostname", "e2e-a", "--privileged", "--cgroupns=host", "-v", "/sys/fs/cgroup:/sys/fs/cgroup:rw",
            "--tmpfs", "/run", "--tmpfs", "/run/lock", "--add-host", f"{HOST}:{self.gateway}",
            command=("paperboat-e2e-machine",))
        wait_for("systemd", 90, lambda: self.in_machine("systemctl", "is-system-running", check=False).strip()
                 in ("running", "degraded"))
        with open(self.path("tokens.json")) as f:
            token = json.load(f)["e2e-a"]
        with open(self.path("token"), "w") as f:
            f.write(token)
        for source, target in [("ca.pem", "/usr/local/share/ca-certificates/e2e-ca.crt"), ("pb", "/home/pbt/pb"),
                               ("token", "/home/pbt/token")]:
            run("docker", "cp", self.path(source), f"{self.machine_container}:{target}")
        run("docker", "cp", os.path.join(HERE, "ws.py"), f"{self.machine_container}:/home/pbt/ws.py")
        self.in_machine("update-ca-certificates")
        self.in_machine("bash", "-c", "chown pbt:pbt /home/pbt/pb /home/pbt/token /home/pbt/ws.py && "
                                      "chmod 755 /home/pbt/pb && chmod 600 /home/pbt/token")
        self.in_machine("bash", "-c", "umask 077 && mkdir -p /home/pbt/.config/paperboat && "
                        f"printf '{{\"server_url\":\"{self.url}\"}}' >/home/pbt/.config/paperboat/config.json", user="pbt")
        self.in_machine("./pb", "--server", self.url, "install", user="pbt", timeout=180)
        paired = self.in_machine("/usr/local/bin/pb", "--server", self.url, "pair", "--enrollment-token-file",
                                 "/home/pbt/token", "--name", "e2e-a", "--json", user="pbt", timeout=180)
        if '"ok":true' not in paired.replace(" ", ""):
            raise Invalid(f"pair answered: {paired[-500:]}")
        self.in_machine("bash", "-c", f"setsid python3 -u /home/pbt/ws.py {ECHO_PORT} >/home/pbt/echo.log 2>&1 </dev/null &",
                        user="pbt")

    def publish(self):
        def create():
            return self.in_machine("/usr/local/bin/pb", "tunnel", str(ECHO_PORT), "--ephemeral", "--background",
                                   "--json", user="pbt")

        out = wait_for("pb tunnel", 120, create)
        match = re.search(r"[a-z0-9.-]+\.public\.example\.test", out)
        if not match:
            raise Invalid(f"pb tunnel printed no public name: {out[-500:]}")
        hostname = match.group(0)

        wait_for("tunnel through the edge", 120, lambda: self.get(hostname) or True)
        return hostname

    # Requests from outside, as a visitor makes them.

    def get(self, hostname, timeout=10):
        with ws.connect((self.gateway, 443), hostname, self.path("pebble-roots.pem"), timeout) as sock:
            sock.sendall(f"GET / HTTP/1.1\r\nHost: {hostname}\r\nConnection: close\r\n\r\n".encode())
            body = b""
            while b"ws-echo-ok" not in body:
                chunk = sock.recv(4096)
                if not chunk:
                    raise Invalid(f"GET https://{hostname}/: {body[:300]!r}")
                body += chunk

    def websocket(self, hostname, timeout=10, messages=(b"probe",)):
        sock, buffer = ws.upgrade((self.gateway, 443), hostname, self.path("pebble-roots.pem"))
        with sock:
            sock.settimeout(timeout)
            for payload in messages:
                ws.echo_once(sock, buffer, payload)

    def http3(self, hostname, timeout=10):
        out = run(self.path("h3get"), f"{self.gateway}:443", hostname, self.path("pebble-roots.pem"), timeout=timeout + 2)
        if "HTTP/3" not in out or "ws-echo-ok" not in out:
            raise Invalid(f"HTTP/3 answered: {out[:300]}")

    def probe(self, label, hostname, kinds, limit):
        """Runs each kind of request at once; every one must succeed within limit seconds."""
        def one(kind):
            began = time.monotonic()
            try:
                getattr(self, kind)(hostname)
                error = None
            except Exception as caught:
                error = str(caught).strip()[-300:]
            took = time.monotonic() - began
            if error is None and took <= limit:
                self.log(f"probe {label} {kind}: ok in {took:.2f}s")
            else:
                self.fail(f"{label}: new {kind} {'failed' if error else 'was slow'} after {took:.2f}s "
                          f"(limit {limit:g}s){': ' + error if error else ''}")

        threads = [threading.Thread(target=one, args=(kind,), daemon=True) for kind in kinds]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join(60)

    def fail(self, message):
        self.failures.append(message)
        self.log("FAIL " + message)

    # The carrier. A machine socket is (protocol, local port) towards the edge's carrier port of that protocol.

    def carriers(self):
        tcp = self.in_machine("ss", "-Htn", "state", "established", "dst", self.gateway, "dport", "=",
                              f":{self.ports['tunnel_tcp']}")
        udp = self.in_machine("ss", "-Huan")
        found = {("tcp", line.split()[2].rsplit(":", 1)[1]) for line in tcp.splitlines() if line.strip()}
        found |= {("udp", line.split()[3].rsplit(":", 1)[1]) for line in udp.splitlines() if line.strip()}
        return sorted(found)

    def rules(self, action, sockets, tag, target=""):
        """iptables rules in the machine matching exactly these sockets, both ways; without a target they only count."""
        lines = []
        for protocol, port in sockets:
            edge = self.ports["tunnel_tcp" if protocol == "tcp" else "tunnel_quic"]
            comment = f"-m comment --comment {tag}:{protocol}:{port} {target}"
            lines.append(f"iptables {action} OUTPUT -p {protocol} -d {self.gateway} --sport {port} --dport {edge} {comment}")
            lines.append(f"iptables {action} INPUT -p {protocol} -s {self.gateway} --sport {edge} --dport {port} {comment}")
        if lines:
            self.in_machine("sh", "-ec", "\n".join(lines))

    def counted(self, tag):
        totals = {}
        for line in self.in_machine("sh", "-c", "iptables -nvxL OUTPUT; iptables -nvxL INPUT").splitlines():
            match = re.search(rf"/\* {tag}:(tcp|udp):(\d+) \*/", line)
            if match:
                key = (match.group(1), match.group(2))
                totals[key] = totals.get(key, 0) + int(line.split()[1])
        return totals

    def busiest(self, tag, traffic):
        """The carrier socket that moved the bytes traffic() caused, or None."""
        sockets = self.carriers()
        self.rules("-I", sockets, tag)
        try:
            traffic()
            time.sleep(1)
            counts = self.counted(tag)
        finally:
            self.rules("-D", sockets, tag)
        self.log(f"carrier bytes ({tag}): " + (" ".join(f"{p}:{port}={n}" for (p, port), n in sorted(counts.items()) if n)
                                              or "none"))
        best = max(counts, key=counts.get, default=None)
        return best if best and counts[best] > BURST else None

    def kill_carrier(self, hostname, client, state, kill_at):
        def hold():
            client.pad = BURST
            time.sleep(4)
            client.pad = 0

        state["held"] = self.busiest("wsscheld", hold) if client.sock else None
        victim = self.busiest("wsscnew", lambda: self.websocket(hostname, messages=[b"x" * BURST] * 16))
        if victim is None:
            raise Invalid("no carrier socket carried a new websocket's traffic")
        time.sleep(max(0.0, kill_at - client.elapsed()))
        self.log(f"FAULT carrier kill: active={victim} held websocket on={state['held']} all={self.carriers()}")
        state["at"] = client.elapsed()
        if victim[0] == "tcp":
            self.in_machine("ss", "-K", "-tn", "dst", self.gateway, "dport", "=", f":{self.ports['tunnel_tcp']}",
                            "sport", "=", f":{victim[1]}")
        else:
            self.rules("-I", [victim], "wsscdrop", "-j DROP")
        state["victim"] = victim
        began = time.monotonic()
        for offset in (0, 1, 3, 10, 30):
            time.sleep(max(0.0, offset - (time.monotonic() - began)))
            self.probe(f"carrier kill +{offset}s", hostname, ("get", "websocket"), 1.0)
        if victim[0] == "tcp":
            state["took_effect"] = victim not in self.carriers()
        else:
            state["took_effect"] = self.counted("wsscdrop").get(victim, 0) > 0
        self.log(f"carrier 30s after the kill: took_effect={state['took_effect']} sockets={self.carriers()}")

    # The edge restart.

    def hand_over(self, hostname, client, state):
        old = self.processes["edge-1"]
        if old.poll() is not None:
            self.fail(f"the first edge had already exited {old.returncode}")
            return
        state["at"] = client.elapsed()
        self.log(f"FAULT edge restart: starting a replacement beside pid {old.pid}")
        new = self.start_edge("edge-2")

        def watch():
            old.wait()
            state["old_exit"] = client.elapsed()
            self.log(f"old edge pid {old.pid} exited {old.returncode} at t={state['old_exit']:.1f}s")

        threading.Thread(target=watch, daemon=True).start()
        began = time.monotonic()
        for offset in (2, 5, 15, 35, 60):
            time.sleep(max(0.0, offset - (time.monotonic() - began)))
            if new.poll() is not None:
                self.fail(f"the replacement edge exited {new.returncode} (edge-2.log)")
            self.probe(f"restart +{offset}s", hostname, ("get", "websocket", "http3"), 10.0)
        with open(os.path.join(self.out, "edge-2.log"), errors="replace") as f:
            if "handover certificates imported" not in f.read():
                self.fail("the replacement edge did not inherit the sockets (no handover line in edge-2.log)")

    def after_drain(self, hostname, client, state, drain):
        """The old edge must be gone by the drain deadline; what answers then is the replacement alone."""
        old = self.processes.get("edge-1")
        if old is None or "edge-2" not in self.processes:
            return
        deadline = state["at"] + drain
        try:
            old.wait(max(1.0, deadline + 15 - client.elapsed()))
        except subprocess.TimeoutExpired:
            pass
        ended = state.get("old_exit", client.elapsed() if old.poll() is not None else None)
        if ended is None or ended > deadline + 15:
            self.fail(f"the old edge outlived the {drain}s drain bound: "
                      + ("still running" if ended is None else f"exited {ended - state['at']:.0f}s after the restart"))
        self.stop("edge-1", 10)
        time.sleep(2)
        if self.processes["edge-2"].poll() is not None:
            self.fail(f"the replacement edge exited {self.processes['edge-2'].returncode} (edge-2.log)")
        self.probe("replacement alone", hostname, ("get", "websocket", "http3"), 10.0)

    def collect(self):
        if getattr(self, "machine_container", None):
            for name, command in [("machine-journal.log", ["journalctl", "--no-pager", "-n", "3000"]),
                                  ("echo.log", ["cat", "/home/pbt/echo.log"]),
                                  ("machine-sockets.log", ["ss", "-tunap"])]:
                try:
                    with open(os.path.join(self.out, name), "w") as f:
                        f.write(self.in_machine(*command, check=False))
                except Exception as error:
                    self.log(f"collect {name}: {error}")

    def cleanup(self):
        for name in list(self.processes):
            self.stop(name, 20)
        for name in self.containers:
            subprocess.run(["docker", "rm", "-fv", name], capture_output=True, timeout=60)


def free(port, privileged=False):
    if privileged:  # not bindable before the sysctl: ask whether anything listens
        return not subprocess.run(["ss", "-Hltn", f"sport = :{port}"], capture_output=True, text=True).stdout.strip()
    with socket.socket() as s:
        try:
            s.bind(("0.0.0.0", port))
            return True
        except OSError:
            return False


def nxdomain(sock):
    while True:
        query, peer = sock.recvfrom(4096)
        end = 12
        while end < len(query) and query[end]:
            end += query[end] + 1
        if end + 5 <= len(query):
            sock.sendto(query[:2] + b"\x81\x83\x00\x01\x00\x00\x00\x00\x00\x00" + query[12:end + 5], peer)


def check(stack, args):
    for step in (stack.prepare_host, stack.certificates, stack.build, stack.backends, stack.server, stack.edge,
                 stack.machine):
        stack.log(f"setup: {step.__name__}")
        step()
    hostname = stack.publish()
    stack.log(f"tunnel https://{hostname}/ answers through the edge")
    client = ws.Client((stack.gateway, 443), hostname, stack.path("pebble-roots.pem"), stack.log)
    wait_for("websocket upgrade through the edge", 60, lambda: client.open() or True)
    stack.probe("before any fault", hostname, ("get", "websocket", "http3"), 10.0)

    kill, handover, problems, threads = {}, {}, [], []

    def fault(name, action, *arguments):
        def body():
            try:
                action(*arguments)
            except Exception as error:
                problems.append(f"{name}: {error}")
                stack.log(f"{name} did not run: {error}")

        thread = threading.Thread(target=body, daemon=True)
        threads.append(thread)
        thread.start()

    def on_second(second):
        if second == args.handover_at:
            fault("edge restart", stack.hand_over, hostname, client, handover)
        if second == max(0, args.kill_at - 12) and args.kill_at >= 0:  # measure first, kill on the second
            fault("carrier kill", stack.kill_carrier, hostname, client, kill, args.kill_at)

    client.run(args.duration, args.grace, on_second)
    for thread in threads:
        thread.join(180)
    held(stack, client, kill, handover, args.drain)
    client.close()
    if "at" in handover:
        stack.after_drain(hostname, client, handover, args.drain)

    if 0 <= args.handover_at < args.duration and "at" not in handover:
        problems.append("the edge restart did not run")
    if 0 <= args.kill_at < args.duration and not kill.get("took_effect"):
        problems.append("the carrier kill did not take effect")
    for failure in stack.failures:
        stack.log(f"SUMMARY failure: {failure}")
    for problem in problems:
        stack.log(f"SUMMARY problem: {problem}")
    return 1 if stack.failures else 2 if problems else 0


def held(stack, client, kill, handover, drain):
    """Judges the held websocket."""
    killed_at, restarted_at = kill.get("at"), handover.get("at")
    cut = None  # when an allowed end cut the connection: echoes still in flight then are not required
    if client.closed:
        at, reason, code = client.closed
        if code == 1001 and restarted_at is not None and -5 <= at - restarted_at - drain <= 10:
            cut = at
            stack.log(f"REPORT held websocket got a clean close 1001 {at - restarted_at:.0f}s after the restart")
        elif killed_at is not None and at >= killed_at and kill.get("held") == kill.get("victim"):
            cut = killed_at
            stack.log(f"REPORT held websocket dropped with the killed carrier, {at - killed_at:.1f}s after the kill: {reason}")
        else:
            after = f", {at - restarted_at:.0f}s after the restart" if restarted_at is not None and at >= restarted_at else ""
            stack.fail(f"held websocket closed with {code} at t={at:.1f}s{after}: {reason}")
    else:
        stack.log("REPORT held websocket still open at the end")
    required = [s for s in client.payload if cut is None or client.sent_at[s] - client.start < cut - 1]
    lost = [s for s in required if s not in client.rtt]
    if lost:
        stack.fail(f"held websocket: {len(lost)} of {len(required)} echoes never returned, first seq={lost[0]}")
    for at, what in client.violations:
        stack.fail(f"held websocket out of order at t={at:.1f}s: {what}")
    stack.log(f"SUMMARY held websocket: sent={len(client.payload)} echoed={len(client.rtt)} "
              f"slowest_echo={max(client.rtt.values(), default=0):.2f}s closed={client.closed}")


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--out", required=True, help="empty directory for logs")
    parser.add_argument("--sha", required=True, help="commit of the tree being checked")
    parser.add_argument("--duration", type=int, default=300, help="seconds of echoes (default 300)")
    parser.add_argument("--handover-at", type=int, default=60, help="edge restart second, -1 to skip")
    parser.add_argument("--kill-at", type=int, default=180, help="carrier kill second (12 or later), -1 to skip")
    parser.add_argument("--drain", type=int, default=30, help="the edge's release drain bound in seconds")
    parser.add_argument("--grace", type=int, default=30, help="seconds to wait for late echoes at the end")
    args = parser.parse_args()
    name = socket.gethostname().lower()
    if re.search(r"^oracle|anvit|eu-1|us-west", name):
        sys.exit(f"refusing to run on {name}: pool runners only")
    os.umask(0o022)
    os.makedirs(args.out, exist_ok=True)
    stack = Stack(os.path.abspath(args.out), args.sha)
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(2))
    status = 2
    try:
        stack.log(f"ws-survival-check sha={args.sha} host={name} duration={args.duration} kill_at={args.kill_at} "
                  f"handover_at={args.handover_at}")
        status = check(stack, args)
    except Exception:
        stack.log("SUMMARY problem: the check did not run\n" + traceback.format_exc())
    finally:
        stack.collect()
        stack.cleanup()
    stack.log(f"RESULT {['PASS', 'FAIL', 'INVALID'][status]} (exit {status})")
    sys.exit(status)


if __name__ == "__main__":
    main()
