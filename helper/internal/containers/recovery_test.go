package containers

import (
	"slices"
	"strings"
	"testing"
)

func TestTheRecoveryCommandGetsPathsAndNoSecrets(t *testing.T) {
	a := DatabaseAccess{Image: "registry.example.test/server:1", DSNFile: "/state/dsn", Files: []string{"/state/ca.pem"}}
	args := a.args("save")
	line := strings.Join(args, " ")
	for _, want := range []string{"src=/state/dsn,dst=/state/dsn,readonly", "src=/state/ca.pem,dst=/state/ca.pem,readonly", "PAPERBOAT_DATABASE_DSN_FILE=/state/dsn"} {
		if !strings.Contains(line, want) {
			t.Errorf("no %s in %s", want, line)
		}
	}
	if !slices.Equal(args[len(args)-2:], []string{"recovery", "save"}) {
		t.Error(line)
	}
	a.Files = nil
	if strings.Contains(strings.Join(a.args("show"), " "), "ca.pem") {
		t.Error("a certificate that is not there is mounted")
	}
}
