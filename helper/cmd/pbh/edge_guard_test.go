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
	rules := filepath.Join(t.TempDir(), "guard.nft")
	if err := os.WriteFile(rules, []byte(edgeGuardRules([]string{"pub0"})), 0o644); err != nil {
		t.Fatal(err)
	}
	const script = `set -e
unshare -n sleep 30 & peer=$!
trap 'kill $peer $listener 2>/dev/null' EXIT
until [ "$(readlink /proc/$peer/ns/net)" != "$(readlink /proc/self/ns/net)" ]; do sleep 0.05; done
ip link add pub0 type veth peer name out0 netns $peer
ip addr add 10.9.0.1/24 dev pub0; ip link set pub0 up; ip link set lo up
nsenter -t $peer -n sh -c 'ip addr add 10.9.0.2/24 dev out0; ip link set out0 up'
nft -f "$1"
python3 -c '
import selectors, socket
s = selectors.DefaultSelector()
for address in (("0.0.0.0", 20000), ("10.9.0.1", 59999)):
    u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u.bind(address); s.register(u, 1)
print("ready", flush=True)
while True:
    for key, _ in s.select():
        data, sender = key.fileobj.recvfrom(9); key.fileobj.sendto(data, sender)
' > "$1.ready" & listener=$!
until [ -s "$1.ready" ]; do kill -0 $listener; sleep 0.05; done
nsenter -t $peer -n python3 -c '
import socket
for port in (20000, 59999, 20001, 9000):
    u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u.settimeout(2); u.connect(("10.9.0.1", port)); u.send(b"x")
    try: answer = u.recv(9).decode()
    except TimeoutError: answer = "silence"
    except ConnectionRefusedError: answer = "refused"
    print(port, answer)
'`
	args := append(slices.Clone(namespace[1:]), "sh", "-c", script, "sh", rules)
	out, err := exec.CommandContext(t.Context(), namespace[0], args...).CombinedOutput()
	if want := "20000 x\n59999 x\n20001 silence\n9000 refused\n"; err != nil || string(out) != want {
		t.Fatalf("got %q, %v; want %q", out, err, want)
	}
}
