package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// pbh doctor fails an edge node without nftables, so install must refuse it before it installs anything.
func TestInstallRefusesAnEdgeHostWithoutNftables(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := requireNft(); err == nil || !strings.Contains(err.Error(), "install nftables") {
		t.Fatalf("a host without nft was accepted: %v", err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "nft"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err := requireNft(); err != nil {
		t.Fatal(err)
	}
}

// UDP to a public tunnel port passes only where a socket listens; the rest is dropped without an answer. The rules run in
// the kernel, in network namespaces of their own: "peer" sends to the host's public interface pub0.
func TestEdgeGuardDropsUDPNobodyListensFor(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("nftables is Linux only")
	}
	namespace := []string{"unshare", "-rn"}
	if exec.Command(namespace[0], append(namespace[1:], "nft", "list", "ruleset")...).Run() != nil {
		namespace = []string{"sudo", "-n", "unshare", "-n"} // a kernel that keeps user namespaces from users
		if out, err := exec.Command(namespace[0], append(namespace[1:], "nft", "list", "ruleset")...).CombinedOutput(); err != nil {
			t.Skipf("no private network namespace with nftables here: %v %s", err, out)
		}
	}
	guard := edgeGuardRules([]string{"pub0"}, true)
	if strings.Contains(guard, "socket wildcard") {
		t.Fatal("nft before 0.9.7 refuses the whole guard, the TCP limits included, for \"socket wildcard\"")
	}
	rules := filepath.Join(t.TempDir(), "guard.nft")
	if err := os.WriteFile(rules, []byte(guard), 0o644); err != nil {
		t.Fatal(err)
	}
	const script = `set -e
unshare -n sleep 30 & peer=$!
trap 'kill $peer $listener 2>/dev/null' EXIT
until [ "$(readlink /proc/$peer/ns/net)" != "$(readlink /proc/self/ns/net)" ]; do sleep 0.05; done
ip link add pub0 type veth peer name out0 netns $peer
ip addr add 10.9.0.1/24 dev pub0; ip addr add fd09::1/64 dev pub0 nodad; ip link set pub0 up; ip link set lo up
nsenter -t $peer -n sh -c 'ip addr add 10.9.0.2/24 dev out0; ip addr add fd09::2/64 dev out0 nodad; ip link set out0 up'
nft -f "$1"
python3 -c '
import selectors, socket
s = selectors.DefaultSelector()
for address in (("0.0.0.0", 20000), ("10.9.0.1", 59999), ("::", 20000), ("fd09::1", 59999)):
    u = socket.socket(socket.AF_INET6 if ":" in address[0] else socket.AF_INET, socket.SOCK_DGRAM)
    if ":" in address[0]: u.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    u.bind(address); s.register(u, 1)
print("ready", flush=True)
while True:
    for key, _ in s.select():
        data, sender = key.fileobj.recvfrom(9); key.fileobj.sendto(data, sender)
' > "$1.ready" & listener=$!
until [ -s "$1.ready" ]; do kill -0 $listener; sleep 0.05; done
nsenter -t $peer -n python3 -c '
import socket
for host in ("10.9.0.1", "fd09::1"):
    for port in (20000, 59999, 20001, 9000):
        u = socket.socket(socket.AF_INET6 if ":" in host else socket.AF_INET, socket.SOCK_DGRAM); u.settimeout(2); u.connect((host, port)); u.send(b"x")
        try: answer = u.recv(9).decode()
        except TimeoutError: answer = "silence"
        except ConnectionRefusedError: answer = "refused"
        print(host, port, answer)
'`
	args := append(slices.Clone(namespace[1:]), "sh", "-c", script, "sh", rules)
	out, err := exec.CommandContext(t.Context(), namespace[0], args...).CombinedOutput()
	want := ""
	for _, host := range []string{"10.9.0.1", "fd09::1"} {
		want += host + " 20000 x\n" + host + " 59999 x\n" + host + " 20001 silence\n" + host + " 9000 refused\n"
	}
	if err != nil || string(out) != want {
		t.Fatalf("got %q, %v; want %q", out, err, want)
	}
}
