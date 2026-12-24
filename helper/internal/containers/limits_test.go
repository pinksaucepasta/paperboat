package containers

import (
	"os"
	"strings"
	"testing"
)

// Beside the server the proxy has at most a quarter of the memory, the server goes first and has no limit, and a changed web proxy
// makes other arguments, so that no container keeps the old one.
func TestTheServerComesBeforeTheRestOnItsMachine(t *testing.T) {
	previous := totalMemory
	totalMemory = func() uint64 { return 8<<30 - 5 }
	t.Cleanup(func() { totalMemory = previous })
	dir, c := t.TempDir(), ServerConfig{Domain: "boat.example.test"}
	server := func() string {
		return strings.Join(serverArgs(dir, c, "owner", false, serverRun{slot: "a", in: LiveServerInputs(dir)}), " ")
	}
	if args := server(); strings.Contains(args, "--memory") || !strings.Contains(args, "--cpu-shares 4096 --oom-score-adj -500") {
		t.Errorf("server: %s", args)
	}
	if args := strings.Join(proxyArgs(dir, c, "owner", false), " "); !strings.Contains(args, "--memory 2013265920 --env GOMEMLIMIT=1811939328") {
		t.Errorf("proxy: %s", args)
	}
	before := server()
	undo, err := WriteProxyEnvironment(dir, []string{"HTTPS_PROXY=http://user:pw@proxy.example.test:1"})
	if err != nil || undo == nil {
		t.Fatal(err)
	}
	after := server()
	if after == before || strings.Contains(after, "pw") || !strings.Contains(after, "--env-file "+proxyEnvironmentFile(dir)) {
		t.Errorf("with a web proxy: %s", after)
	}
	if info, err := os.Stat(proxyEnvironmentFile(dir)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the proxy's file: %v %v", info, err)
	}
	if again, err := WriteProxyEnvironment(dir, []string{"HTTPS_PROXY=http://user:pw@proxy.example.test:1"}); err != nil || again != nil {
		t.Errorf("the same proxy counts as a change: %v", err)
	}
	if err := undo(); err != nil || server() != before {
		t.Errorf("taken back: %v", err)
	}
}
