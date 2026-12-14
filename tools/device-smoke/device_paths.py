#!/usr/bin/env python3
"""F21-49 (rebind), F21-51 (relay paths), F21-160 (direct): those checks with a Mac, Windows or Linux machine as the target.
TARGET is a hosted runner paired to the production account (macpool / winpool), a Linux container on --host (--linux), or
PEER a Linux container on --host (or a Linux machine itself, --peer-ssh) paired to the same account (tools/probe/canary-setup.sh);
both end up in results/<check>-<target kind>-*.json.

  device_paths.py rebind     --mac macpool-3 --name relmw-mac  --peer relmw-p1 [--peer-ip-of ...]
  device_paths.py relay      --windows (PB_SMOKE_WINDOWS_PB, SMOKE_WINDOWS_SSH) --name relmw-win --peer relmw-p1 --relay IP --relay IP
  device_paths.py rebind|relay|direct|udp443 --host HOST --linux CT --name CT --peer PEER [--relay IP ...]

rebind: the target loses its network for --outage-seconds (everything except the SSH that drives it), and while it is away
its UDP source ports move (macOS: a userspace NAT behind a utun, mac_udp_nat.py, changes every flow's outbound port while the daemon runs; Windows: a WinDivert
filter that rewrites the source port, pydivert; Linux: the host flushes the target's conntrack entries and masquerades its
UDP to a new port range, as the old rebind.py did from the Docker host),
then the peer execs INTO it: the first exec must succeed within --limit s of the network returning, the next three too,
and the outbound exec from the target works.
relay: cold first contact (daemons restarted) target -> peer: relay allowed (then a 1 MB reply), every packet to the given
relays dropped, the direct path to the peer's addresses dropped.
direct (Linux target, F21-160): a long exec target->peer prints a line every 0.5 s; mid-stream the direct path between the
two containers is dropped on the host and the output must resume within --limit s with every line; then the target's link
is limited to --mtu bytes and a 20 MB exec output from the peer must arrive intact (sha256 equal).
All rules are removed on every exit path; a root/admin timer on the device removes them even when this script dies.
"""
from results_dir import results_dir
import argparse, base64, contextlib, hashlib, json, os, re, shlex, subprocess, sys, threading, time
from pathlib import Path

HERE = Path(__file__).resolve().parent
SSH = shlex.split(os.environ.get("PB_MAC_SSH", "ssh -o BatchMode=yes"))  # PB_MAC_SSH=~/.mac-vm/ssh.sh for the macmini VM (host: vm)
sys.path.insert(0, str(HERE))
RANGE = "41000-41999"
PF_CUT = "com.apple/pbsmoke-cut"
PF_NAT = "com.apple/pbsmoke-nat"  # a separate anchor: the cut rules are loaded and flushed on their own
NAT_LOG, NAT_PID = "/tmp/nat.log", "/tmp/nat.pid"


def ssh(host, script, timeout=120, command=("ssh", "-o", "BatchMode=yes")):
    done = subprocess.run([*command, host, script], capture_output=True, text=True, timeout=timeout, stdin=subprocess.DEVNULL)
    return done.returncode, (done.stdout + done.stderr).strip()


def msh(host, script, timeout=120):
    return ssh(host, script, timeout, SSH)


class Mac:
    kind = "mac"
    echo = "echo"
    pb_path = "/usr/local/bin/pb"

    def __init__(self, host, name, cut_ips):
        self.host, self.name, self.cut_ips = host, name, cut_ips

    def pb(self, *args, timeout=120):
        return msh(self.host, f"perl -e 'alarm shift; exec @ARGV' {timeout} {self.pb_path} {shlex.join(args)}", timeout + 20)  # macOS has no timeout(1)

    def restart_daemon(self):
        return msh(self.host, f"sudo -n {self.pb_path} service restart", 120)

    def _pf(self, anchor, rules, seconds, kill_ips=()):
        rc, out = msh(self.host, f"printf %s {shlex.quote(rules)} | sudo -n pfctl -a {anchor} -f - 2>&1 && sudo -n pfctl -E 2>&1 | sed -n 's/.*Token : //p'", 60)
        if rc:
            raise RuntimeError(f"pf anchor {anchor} not loaded: {out[-200:]}")
        # kill only the states of the cut addresses (an established flow passes on its state); `-F states`/`-F all` would kill every live flow
        kills = "; ".join(f"sudo -n pfctl -k 0.0.0.0/0 -k {ip}" for ip in kill_ips) or "true"
        msh(self.host, f"{kills} >/dev/null 2>&1; (sudo -n sh -c 'sleep {seconds}; /sbin/pfctl -a {anchor} -F rules' >/dev/null 2>&1 &)", 60)
        return out.splitlines()[-1] if out else ""

    def _unpf(self, anchor, token):
        msh(self.host, f"sudo -n pfctl -a {anchor} -F rules; " + (f"sudo -n pfctl -X {token}" if token.isdigit() else "true"), 60)

    @contextlib.contextmanager
    def rules(self, anchor, rules, seconds, kill_ips=()):
        token = self._pf(anchor, rules, seconds, kill_ips)
        try:
            yield
        finally:
            self._unpf(anchor, token)

    def cut_all(self, seconds):
        """Everything pb talks to (the API and the hosted relays, which here also host the peer) is dropped, except their port 22:
        the SSH that drives the Mac may run over one of them, and a machine-wide cut would sever it."""
        ips = " ".join(self.cut_ips)
        return self.rules(PF_CUT, f"block drop quick proto {{ tcp udp }} from any to {{ {ips} }} port != 22\nblock drop quick proto {{ tcp udp }} from {{ {ips} }} port != 22 to any\n", seconds, self.cut_ips)

    def udp_blocked(self, allow, seconds):
        ports = " ".join(str(p) for p in allow)
        return self.rules(PF_CUT, f"pass out quick proto udp from any to any port {{ {ports} }}\nblock drop out quick proto udp from any to any\n", seconds)

    def cut_addresses(self, addresses, ports, protocols, seconds):
        """Drop `protocols` traffic to and from `addresses` on `ports` (pf ranges a:b)."""
        ip, port = " ".join(addresses), " ".join(p.replace("-", ":") for p in ports)
        return self.rules(PF_CUT, f"block drop quick proto {{ {' '.join(p.lower() for p in protocols)} }} from any to {{ {ip} }} port {{ {port} }}\n"
                                  f"block drop quick proto {{ {' '.join(p.lower() for p in protocols)} }} from {{ {ip} }} port {{ {port} }} to any\n", seconds, addresses)

    def udp_ports(self):
        return set(msh(self.host, "sudo -n lsof -nP -iUDP 2>/dev/null | awk '$1==\"pb\" {print $9}' | sort -u")[1].split())

    @contextlib.contextmanager
    def nat_front(self, seconds):
        """pf's nat does not translate the Mac's own traffic (its state table keeps the source port, checked on macOS 26), so
        pf routes the daemon's UDP to the cut addresses into a utun device and mac_udp_nat.py is the NAT behind it: every flow
        leaves from a port of the script's own (41000-41999), and rebind() changes all of them while the daemon runs."""
        rc, host_ip = msh(self.host, "ipconfig getifaddr $(route -n get default | awk '/interface:/ {print $2}')")
        if rc or not re.fullmatch(r"[0-9.]+", host_ip):
            raise RuntimeError(f"no primary address on the Mac: {host_ip[-100:]}")
        far = " ".join(f"--far {ip}" for ip in self.cut_ips)
        subprocess.run([*SSH, self.host, "cat >/tmp/mac_udp_nat.py"], input=(HERE / "mac_udp_nat.py").read_text(), text=True, check=True, timeout=60)
        rc, out = msh(self.host, f"sudo -n rm -f {NAT_LOG}; sudo -n sh -c 'python3 /tmp/mac_udp_nat.py 10.99.0.1 {host_ip} {NAT_LOG} {far} --seconds {seconds} >/tmp/nat.out 2>&1 </dev/null & echo $! >{NAT_PID}'; sleep 3; cat /tmp/nat.out", 60)
        utun = out.split()[-1] if out.startswith("ready") else ""
        if not utun:
            raise RuntimeError(f"the NAT did not start: {out[-200:]}")
        ips = " ".join(self.cut_ips)
        rules = f"pass out quick route-to ({utun} 10.99.0.2) inet proto udp from {host_ip} port {{ 1:40999 42000:65535 }} to {{ {ips} }}\n"
        with self.rules(PF_NAT, rules, seconds, self.cut_ips):  # states of the flows made before the rule would bypass it
            try:
                yield
            finally:
                msh(self.host, f"sudo -n kill $(cat {NAT_PID}) 2>/dev/null; sudo -n pfctl -a {PF_NAT} -F rules >/dev/null 2>&1; sudo -n rm -f {NAT_PID}", 60)

    @contextlib.contextmanager
    def rebind(self, seconds):
        """The NAT changes the outbound port of every flow (SIGUSR1); the daemon is not restarted and is told nothing."""
        rc, out = msh(self.host, f"sudo -n kill -USR1 $(cat {NAT_PID}); sleep 1; grep -c rebind {NAT_LOG}")
        if rc or not out.strip().isdigit() or int(out.strip()) == 0:
            raise RuntimeError(f"the NAT did not rebind any flow: {out[-200:]}")
        yield lambda: int(msh(self.host, f"grep -c rebind {NAT_LOG}")[1] or 0)  # flows that moved to a new outbound port


class Windows:
    kind = "windows"
    echo = "cmd /c echo"

    def __init__(self, name):
        import winhost
        self.device, self.pbexe, self.name = winhost.device(), winhost.pb_path(), name
        if not self.device:
            raise SystemExit("PB_SMOKE_WINDOWS_PB and SMOKE_WINDOWS_SSH must name the Windows runner")

    def pb(self, *args, timeout=120):
        done = self.pbexe.run_remote(list(args), timeout=timeout)
        return done.returncode, (done.stdout + done.stderr).strip()

    def restart_daemon(self):
        return self.pb("service", "restart")

    def nat_front(self, seconds):
        return contextlib.nullcontext()  # the WinDivert NAT of rebind() starts during the cut

    def cut_all(self, seconds):
        import winhost
        if winhost.PEER_CUT:  # the outage on the peer: pb.exe keeps its sockets, so the rebind is one the daemon lives through
            return winhost.peer_cut_held('all')
        return self.device.cut_network(seconds)

    def udp_blocked(self, allow, seconds):
        return self.device.udp_blocked(allow)

    def cut_addresses(self, addresses, ports, protocols, seconds):
        return self.device.cut_network(seconds, addresses=addresses, ports=ports, protocols=protocols)

    @contextlib.contextmanager
    def rebind(self, seconds):
        """WinDivert (pydivert, signed driver, installed from PyPI) rewrites the source port of outgoing UDP to the
        range and the destination port of the replies back: a NAT whose mapping changed. Killed after `seconds`."""
        script = DIVERT.replace("@RANGE@", RANGE.split("-")[0]).replace("@SECONDS@", str(seconds))
        with self.device.temp_dir("pb-divert") as directory:
            path = directory / "divert.py"
            path.write_text(script)
            self.device.ps("install pydivert", "py -m pip install --quiet pydivert 2>&1 | Out-String", timeout=300)
            log = directory / "divert.log"
            log.write_text("")
            proc = self.device.spawn(["py", str(path), str(log)], directory)
            time.sleep(8)
            if proc.returncode() is not None:
                raise RuntimeError("the WinDivert NAT exited: " + proc.stderr()[-300:].decode(errors="replace"))
            try:
                yield lambda: len(log.read_text().split("\n")) - 1  # UDP flows whose source port was rewritten
            finally:
                proc.kill()
                self.device.ps("stop the WinDivert NAT", "Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -like '*divert.py*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }")


class Linux:
    """A Linux target as a container on the Docker host (the old direct_path.py / rebind.py / relay_paths.py shape):
    pb runs in the container as its user, and every cut is a host iptables rule between the container addresses,
    with a dead-man timer on the host removing them even when this script dies."""
    kind = "linux"
    echo = "echo"
    pb_path = "/usr/local/bin/pb"

    def __init__(self, host, ct, name, user="pbt"):
        self.host, self.ct, self.name = host, ct, name
        self.prefix = f"sudo -n docker exec -u {user} -e HOME=/home/{user} -e XDG_RUNTIME_DIR=/run/user/$(sudo -n docker exec {ct} id -u {user}) -w /home/{user} {ct}"

    def pb(self, *args, timeout=120):
        return ssh(self.host, f"{self.prefix} sh -c {shlex.quote(f'timeout {timeout} {self.pb_path} {shlex.join(args)}')}", timeout + 20)

    def restart_daemon(self):
        return ssh(self.host, f"{self.prefix} sudo -n systemctl restart paperboatd")

    def _ip(self):
        rc, ip = ssh(self.host, f"sudo -n docker inspect -f '{{{{range .NetworkSettings.Networks}}}}{{{{.IPAddress}}}}{{{{end}}}}' {self.ct}")
        if rc or not re.fullmatch(r"[0-9.]+", ip or ""):
            raise RuntimeError(f"no address of the Linux target container {self.ct}: {ip[-200:]}")
        return ip

    @contextlib.contextmanager
    def _rules(self, insert, undo, seconds):
        ssh(self.host, f"(sudo -n sh -c 'sleep {seconds}; {undo}' >/dev/null 2>&1 &)", 60)  # the dead man first
        rc, out = ssh(self.host, insert, 60)
        if rc:
            raise RuntimeError(f"host rules not applied: {out[-200:]}")
        try:
            yield
        finally:
            ssh(self.host, undo, 60)

    def _drop_pair(self, *rules):
        """(insert, undo) for DOCKER-USER DROP rules given without the chain."""
        insert, undo = [], []
        for rule in rules:
            insert.append(f"sudo -n iptables -I DOCKER-USER {rule} -j DROP")
            undo.append(f"sudo -n iptables -D DOCKER-USER {rule} -j DROP 2>/dev/null; true")
        return "; ".join(insert), "; ".join(undo)

    def cut_all(self, seconds):
        ip = self._ip()
        insert, undo = self._drop_pair(f"-s {ip}", f"-d {ip}")
        return self._rules(insert, undo, seconds)

    @staticmethod
    def udp_rules(ip, allow):
        """Outbound UDP except `allow` dropped, and its replies: (outbound rule, inbound rule)."""
        out_denied = "".join(f" ! --dport {port}" for port in allow)
        in_denied = "".join(f" ! --sport {port}" for port in allow)
        return f"-s {ip} -p udp{out_denied}", f"-d {ip} -p udp{in_denied}"

    def udp_blocked(self, allow, seconds):
        insert, undo = self._drop_pair(*self.udp_rules(self._ip(), allow))
        return self._rules(insert, undo, seconds)

    @staticmethod
    def cut_rules(ip, addresses, ports, protocols):
        """DROP rules to and from `addresses` on `ports` (ranges as iptables takes them), both directions."""
        rules = []
        for address in addresses:
            for protocol in protocols:
                for port in ports:
                    rules.append(f"-s {ip} -d {address} -p {protocol.lower()} --dport {port}")
                    rules.append(f"-s {address} -d {ip} -p {protocol.lower()} --sport {port}")
        return rules

    def cut_addresses(self, addresses, ports, protocols, seconds):
        insert, undo = self._drop_pair(*self.cut_rules(self._ip(), addresses, ports, protocols))
        return self._rules(insert, undo, seconds)

    def cut_between(self, peer_ip, seconds):
        """All traffic between this container and the peer's address dropped on the host (the direct path)."""
        ip = self._ip()
        insert, undo = self._drop_pair(f"-s {ip} -d {peer_ip}", f"-s {peer_ip} -d {ip}")
        return self._rules(insert, undo, seconds)

    def nat_front(self, seconds):
        return contextlib.nullcontext()  # the masquerade of rebind() starts during the cut

    @contextlib.contextmanager
    def rebind(self, seconds):
        """Conntrack flushed and the target's UDP masqueraded to RANGE on the host while it is cut: its source
        ports move under the running daemon (the old rebind.py)."""
        ip = self._ip()
        ssh(self.host, f"sudo -n conntrack -D -s {ip}; sudo -n conntrack -D -d {ip}; true", 60)
        lo, hi = (int(part) for part in RANGE.split("-"))
        rule = f"-s {ip} -p udp -j MASQUERADE --to-ports {RANGE} --random-fully"
        insert = f"sudo -n iptables -t nat -I POSTROUTING {rule}"
        undo = f"sudo -n iptables -t nat -D POSTROUTING {rule} 2>/dev/null; true"
        with self._rules(insert, undo, seconds):
            yield lambda: moved_count(ssh(self.host, "sudo -n conntrack -L 2>/dev/null", 60)[1], ip, lo, hi)

    def set_mtu(self, mtu):
        rc, _ = ssh(self.host, f"sudo -n docker exec {self.ct} ip link set eth0 mtu {mtu}", 60)
        return rc == 0

    def spawn_stream(self, peer_name, script):
        """The long exec target->peer as a process whose lines the caller timestamps."""
        command = f"{self.prefix} {self.pb_path} exec {peer_name} -- sh -c {shlex.quote(script)}"
        return subprocess.Popen(ssh_argv(self.host, command), stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)

    def exec_output_sha256(self, peer_name, total):
        """sha256 of the peer's `total` bytes of exec output into this target, computed here so no shell layer
        re-quotes the pipeline (the old direct_path.py)."""
        body = f"#!/bin/sh\ntimeout 250 {self.pb_path} exec {peer_name} -- sh -c 'yes 0123456789abcdef | head -c {total}' 2>/dev/null | sha256sum\n"
        encoded = base64.b64encode(body.encode()).decode()
        ssh(self.host, f"echo {encoded} | base64 -d | sudo -n docker exec -i {self.ct} sh -c 'cat > /tmp/mtu.sh'", 60)
        rc, out = ssh(self.host, f"{self.prefix} sh /tmp/mtu.sh", 400)
        return out.split()[0] if rc == 0 and out.split() else ""


def ssh_argv(host, script):
    return ["ssh", "-o", "BatchMode=yes", host, script]


def moved_count(conntrack_text, ip, lo, hi):
    """Conntrack entries of `ip` whose source port is in [lo, hi]: the flows the masquerade moved."""
    count = 0
    for line in (conntrack_text or "").splitlines():
        src = re.search(rf"\bsrc={re.escape(ip)}\b", line)
        sport = re.search(r"\bsport=(\d+)", line)
        if src and sport and lo <= int(sport.group(1)) <= hi:
            count += 1
    return count


def worst_stall(cut, stamps):
    """Longest gap between the cut and the next stream line, and between lines after it (inf: none arrived)."""
    after = [stamp for stamp in stamps if stamp >= cut]
    gaps = [b - a for a, b in zip([cut] + after, after)]
    return max(gaps) if gaps else float("inf")


def mtu_digest(total, chunk=b"0123456789abcdef\n"):
    """sha256 of the first `total` bytes of `chunk` repeated: the intact 20 MB the direct check expects."""
    return hashlib.sha256((chunk * (total // len(chunk) + 1))[:total]).hexdigest()


DIVERT = r'''
import pydivert, time
import sys
base, end, mapping = @RANGE@, time.time() + @SECONDS@, {}
with pydivert.WinDivert("udp and !loopback and udp.DstPort != 53 and udp.SrcPort != 53") as handle:
    for packet in handle:
        if time.time() > end:
            handle.send(packet); break
        if packet.is_outbound:
            if packet.src_port not in mapping:
                mapping[packet.src_port] = base + len(mapping) % 900
                open(sys.argv[1], "a").write(f"{packet.src_port} {mapping[packet.src_port]}\n")
            packet.src_port = mapping[packet.src_port]
        else:
            back = {v: k for k, v in mapping.items()}.get(packet.dst_port)
            if back is not None:
                packet.dst_port = back
        handle.send(packet)
'''


class Peer:
    """A Linux peer: a container ct on ssh host `host`, or (ct is the machine name, direct=True) the Linux machine at `host` itself."""

    def __init__(self, host, ct, direct=False, user=None):
        self.host, self.ct, self.direct = host, ct, direct
        if direct:
            self.prefix = f"sudo -n -u {user} env HOME=/home/{user} XDG_RUNTIME_DIR=/run/user/$(id -u {user})" if user else ""
        else:  # a container; --peer-user names its user (the fleet's test-l2 runs pb as tester), default pbt
            user = user or "pbt"
            self.prefix = f"sudo -n docker exec -u {user} -e HOME=/home/{user} -e XDG_RUNTIME_DIR=/run/user/$(sudo -n docker exec {ct} id -u {user}) -w /home/{user} {ct}"

    def run(self, command, timeout=60):
        return ssh(self.host, f"{self.prefix} sh -c {shlex.quote(f'timeout {timeout} {command}')}", timeout + 20)

    def exec_into(self, target, timeout=15):
        start = time.time()
        rc, out = self.run(f"/usr/local/bin/pb exec {target.name} -- {target.echo} peer-ok", timeout)
        return rc == 0 and "peer-ok" in out, time.time() - start, out[-160:]

    def restart_daemon(self):
        return ssh(self.host, f"{self.prefix} sudo -n systemctl restart paperboatd")

    def ip(self):
        """The peer container's address on the Docker host (the direct check drops between the two)."""
        if self.direct:
            return ""
        rc, ip = ssh(self.host, f"sudo -n docker inspect -f '{{{{range .NetworkSettings.Networks}}}}{{{{.IPAddress}}}}{{{{end}}}}' {self.ct}")
        return ip if rc == 0 else ""

    def addresses(self):
        """The addresses the target may reach the peer at: its public (host) address, as the relay sees it."""
        rc, out = self.run("curl -fsS --max-time 10 https://api.ipify.org || true", 20)
        return [out.strip()] if re.fullmatch(r"[0-9.]+", out.strip()) else []


class Report:
    def __init__(self, stem):
        self.stem, self.checks = stem, []

    def add(self, name, ok, detail=""):
        self.checks.append({"check": name, "status": "PASS" if ok else "FAIL", "detail": detail})
        print(("PASS " if ok else "FAIL ") + name + " " + detail, flush=True)

    def finish(self):
        out = results_dir(__file__) / f"{self.stem}-{time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())}.json"
        out.parent.mkdir(exist_ok=True)
        out.write_text(json.dumps({"checks": self.checks}, indent=1) + "\n")
        print("result:", out)
        return 0 if all(c["status"] == "PASS" for c in self.checks) else 1


def rebind(args, target, peer):
    report = Report(f"rebind-{target.kind}")
    total = args.outage_seconds + 60
    front = contextlib.ExitStack()
    front.enter_context(target.nat_front(total + 600))  # the NAT is in place before the baseline: the mapping that changes is one both sides used
    time.sleep(10)
    ok, took, out = peer.exec_into(target, 60)
    report.add(f"baseline exec peer->{target.kind}", ok, f"{took:.1f} s {out}")
    start = time.time()
    rc, out = target.pb("exec", peer.ct, "--", "true", timeout=60)
    report.add(f"baseline exec {target.kind}->peer", rc == 0, f"{time.time() - start:.1f} s {out[-120:]}")
    cut = contextlib.ExitStack()
    try:
        held = cut.enter_context(target.cut_all(total))
        report.add("network of the peer cut" if isinstance(held, list) else f"network of the {target.kind} machine cut", True)
        time.sleep(min(30, args.outage_seconds // 4))
        with target.rebind(total) as moved:
            report.add(f"UDP source ports of the {target.kind} machine rebound", True)
            time.sleep(args.outage_seconds - min(30, args.outage_seconds // 4))
            cut.close()  # the network returns
            returned = time.time()
            if isinstance(held, list):  # the peer-side cut's capture
                report.add("the cut held (capture on the peer)", " sent=0 " in held[0], held[0])
            first = None
            while time.time() < returned + 90:
                if peer.exec_into(target, 12)[0]:
                    first = time.time() - returned
                    break
            report.add(f"first inbound exec peer->{target.kind} after the network returned", first is not None and first <= args.limit,
                       f"{first:.1f} s (limit {args.limit:.0f} s)" if first is not None else "no success within 90 s")
            report.add("after the return the machine's UDP traffic uses rebound ports", moved() > 0, f"{moved()} rebound UDP ports/flows")
            report.add("the next three inbound execs succeed", all(peer.exec_into(target, 20)[0] for _ in range(3)))
            start = time.time()
            rc, out = target.pb("exec", peer.ct, "--", "true", timeout=60)
            report.add(f"outbound exec {target.kind}->peer", rc == 0, f"{time.time() - start:.1f} s {out[-120:]}")
    finally:
        cut.close()
        front.close()
    return report.finish()


def cold_exec(report, target, peer, label, limit):
    target.restart_daemon()
    peer.restart_daemon()
    time.sleep(10)
    start = time.time()
    rc, out = target.pb("exec", peer.ct, "--", "echo", "first-contact", timeout=120)
    took = time.time() - start
    ok = rc == 0 and "first-contact" in out
    report.add(f"{label}: cold exec {target.kind}->peer", ok and took <= limit, f"{took:.1f} s (limit {limit:.0f} s)" if ok else out[-160:])
    return ok


def relay(args, target, peer):
    """The hosted relays share their hosts with the peer here, so a relay is cut by address and relay ports, and the direct
    path to the peer by its address and every other UDP port."""
    report = Report(f"relay-paths-{target.kind}")
    cold_exec(report, target, peer, "relay allowed", args.limit)
    rc, out = target.pb("exec", peer.ct, "--", "sh", "-c", "yes xxxxxxxxxxxxxxx | head -c 1000000", timeout=120)
    report.add("relay allowed: 1 MB output arrives", rc == 0 and out.count("x") == 937500, f"{out.count('x')} of 937500 bytes")
    relay_ports = args.relay_ports.split(",")
    if args.same_lan:  # only two machines on one LAN can meet with both relays gone; behind two NATs nothing can punch through
        with target.cut_addresses(args.relay, relay_ports, ("TCP", "UDP"), 600):
            cold_exec(report, target, peer, "no usable relay (both hosted relays dropped)", args.limit)
    addresses = [args.peer_address] if args.peer_address else peer.addresses()
    report.add("address of the peer found", bool(addresses), ",".join(addresses))
    others = [f"1024-{int(relay_ports[0]) - 2}", f"{int(relay_ports[-1]) + 1}-65535"]
    with target.cut_addresses(addresses, others, ("UDP",), 600):
        cold_exec(report, target, peer, "direct path dropped, relay allowed", args.limit)
    return report.finish()


def udp443(args, target, peer):
    """PR-02: outbound UDP except 53/443 dropped on the target, its carrier restarted: exec both ways works (the edge carrier falls back to HTTP/2)."""
    report = Report(f"udp-blocked-{target.kind}")
    ok, took, out = peer.exec_into(target, 60)
    report.add("exec peer->target before the block", ok, f"{took:.1f} s {out}")
    with target.udp_blocked((53, 443), 600):
        report.add("outbound UDP except 53 and 443 dropped on the target", True)
        target.restart_daemon()
        start, first = time.time(), None
        while time.time() < start + 90:
            if peer.exec_into(target, 20)[0]:
                first = time.time() - start
                break
        report.add("exec peer->target with UDP blocked, daemon restarted", first is not None, f"{first:.1f} s" if first is not None else "no success within 90 s")
        t = time.time()
        rc, out = target.pb("exec", peer.ct, "--", "echo", "udp-blocked-out", timeout=90)
        report.add("exec target->peer with UDP blocked", rc == 0 and "udp-blocked-out" in out, f"{time.time() - t:.1f} s {out[-100:]}")
    ok, took, out = peer.exec_into(target, 60)
    report.add("exec peer->target after the block was removed", ok, f"{took:.1f} s {out}")
    return report.finish()


LINES = 80       # the direct check's stream: one line every 0.5 s (the old direct_path.py)
PERIOD = 0.5
STREAM_BEFORE_CUT = 12


def direct(args, target, peer):
    """F21-160 with a Linux target: a dead direct path is noticed in seconds (the stream resumes over the
    relay), and a 20 MB output arrives intact over a link limited to --mtu (the old direct_path.py)."""
    if not hasattr(target, "spawn_stream") or not peer.ip():
        raise RuntimeError("the direct check needs a Linux container target and a container peer on --host")
    report = Report(f"direct-path-{target.kind}")
    rc, out = target.pb("exec", peer.ct, "--", "true", timeout=90)
    report.add(f"baseline exec {target.kind}->peer", rc == 0, out[-120:])
    script = f"i=0; while [ $i -lt {LINES} ]; do echo $i; i=$((i+1)); sleep {PERIOD}; done"
    proc = target.spawn_stream(peer.ct, script)
    stamps, lines = [], []

    def reader():
        for line in proc.stdout:
            if line.strip().isdigit():
                stamps.append(time.time())
                lines.append(int(line.strip()))

    thread = threading.Thread(target=reader, daemon=True)
    thread.start()
    mtu_set = False
    try:
        time.sleep(STREAM_BEFORE_CUT)
        cut = time.time()
        with target.cut_between(peer.ip(), 600):
            thread.join(timeout=LINES * PERIOD + 120)
            proc.wait(timeout=30)
        worst = worst_stall(cut, stamps)
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=30)
    report.add(f"all {LINES} lines of the stream arrived in order", lines == list(range(LINES)), f"{len(lines)} lines")
    report.add(f"stream resumed over the relay within {args.limit:.0f} s of the drop", worst <= args.limit,
               f"longest stall after the drop {worst:.1f} s")
    time.sleep(5)
    try:
        mtu_set = target.set_mtu(args.mtu)
        report.add(f"link of {target.kind} limited to {args.mtu} bytes", mtu_set, "")
        got = target.exec_output_sha256(peer.ct, 20_000_000) if mtu_set else ""
        want = mtu_digest(20_000_000)
        report.add("20 MB exec output peer->target intact over the limited link", got == want,
                   f"sha256 {got[:16]} want {want[:16]}")
    finally:
        if mtu_set:
            target.set_mtu(1500)
    return report.finish()


def target_of(args):
    """The one target a run names: --mac HOST, --linux CONTAINER (on --host) or --windows."""
    named = [name for name, value in (("--mac", args.mac), ("--linux", args.linux), ("--windows", args.windows)) if value]
    if len(named) != 1:
        raise SystemExit(f"name exactly one target (--mac HOST, --linux CONTAINER or --windows), got {named or 'none'}")
    if args.linux:
        if not args.host:
            raise SystemExit("--linux needs --host (the Docker host running both containers)")
        if args.peer_ssh:
            raise SystemExit("--linux target is a container on --host; its peer is the other container there (no --peer-ssh)")
        return Linux(args.host, args.linux, args.name, user=args.linux_user)
    if args.mac:
        return Mac(args.mac, args.name, args.cut_ip)
    return Windows(args.name)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("check", choices=["rebind", "relay", "udp443", "direct"])
    parser.add_argument("--host", help="the Docker host running the peer container (not needed with --peer-ssh)")
    parser.add_argument("--mac", help="SSH host of the Mac")
    parser.add_argument("--linux", help="container of the Linux target on --host (its machine name is --name)")
    parser.add_argument("--linux-user", default="pbt", help="the OS user that runs pb in the --linux container (default pbt)")
    parser.add_argument("--windows", action="store_true")
    parser.add_argument("--name", required=True, help="the target's machine name")
    parser.add_argument("--peer", required=True, help="container of the Linux peer (also its machine name)")
    parser.add_argument("--peer-ssh", help="the peer is this Linux machine itself (--peer is its machine name), not a container on --host")
    parser.add_argument("--peer-user", help="the OS user that runs pb: with --peer-ssh on that host, else in the --peer container (default pbt)")
    parser.add_argument("--peer-address", help="the address the target reaches the peer at (default: the peer's public address)")
    parser.add_argument("--outage-seconds", type=int, default=120)
    parser.add_argument("--limit", type=float, default=None, help="seconds (defaults: rebind 10, relay 15, direct 12)")
    parser.add_argument("--mtu", type=int, default=1350, help="direct: the target link limit in bytes (default 1350)")
    parser.add_argument("--cut-ip", action="append", default=[], help="Mac only, rebind: an address the cut drops (the API, the hosted relays); repeat")
    parser.add_argument("--relay", action="append", default=[], help="address of a hosted relay (repeat)")
    parser.add_argument("--same-lan", action="store_true", help="the peer is on the target's LAN: also check with no usable relay")
    parser.add_argument("--relay-ports", default="7274,7275", help="the relays' ports, first to last (TCP and UDP)")
    args = parser.parse_args()
    if not args.host and not args.peer_ssh:
        parser.error("pass --host (the Docker host running the peer container) or --peer-ssh")
    target = target_of(args)
    peer = Peer(args.peer_ssh or args.host, args.peer, direct=bool(args.peer_ssh), user=args.peer_user)
    if args.limit is None:
        args.limit = {"rebind": 10.0, "relay": 15.0, "direct": 12.0, "udp443": 10.0}[args.check]
    sys.exit({"rebind": rebind, "relay": relay, "udp443": udp443, "direct": direct}[args.check](args, target, peer))


if __name__ == "__main__":
    main()
