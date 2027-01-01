package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

func TestAdminMachinePrintsTheServersCommand(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	docker := `#!/bin/sh
case "$*" in
*"paperboat-server admin machine-code -command -parts console,admin") echo "curl -fsSL https://get.example.test/selfhost | PAPERBOAT_JOIN=pbm_x sh -s -- --api https://api.example.test" ;;
*) echo "another machine already runs this part; remove it there first" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(docker), 0o755); err != nil {
		t.Fatal(err)
	}
	ask := func(parts ...string) (string, error) {
		var out bytes.Buffer
		err := run(t.Context(), append([]string{"admin", "machine", "--state-dir", dir}, parts...), &out)
		return out.String(), err
	}
	if _, err := ask("console,admin"); err == nil || !strings.Contains(err.Error(), "does not run on this machine") {
		t.Fatalf("without a server here: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, containers.ServerConfigFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := ask("console,admin")
	if err != nil || !strings.Contains(out, "\n\ncurl -fsSL https://get.example.test/selfhost | PAPERBOAT_JOIN=pbm_x sh ") {
		t.Fatalf("%q %v", out, err)
	}
	if out, err := ask("watcher"); err == nil || out != "" {
		t.Fatalf("a refusal of the server: %q %v", out, err)
	}
	for _, parts := range [][]string{nil, {"server"}, {"console,node"}, {"console", "admin"}} {
		if _, err := ask(parts...); err == nil {
			t.Fatalf("%v was accepted", parts)
		}
	}
}
