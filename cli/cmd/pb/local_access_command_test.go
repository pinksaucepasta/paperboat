package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// useGuardStatus makes the machine guard report status for the local access commands.
func useGuardStatus(t *testing.T, status machineguard.RuntimeStatus, err error) context.Context {
	t.Helper()
	return withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.guardStatus = func(context.Context) (machineguard.RuntimeStatus, error) { return status, err }
	})
}

// A config file written before the guard owned the domain still carries one; it is ignored.
func TestLocalAccessIgnoresAStaleDomainInTheConfigFile(t *testing.T) {
	ctx := useGuardStatus(t, machineguard.RuntimeStatus{BrowserDomain: "ppr.example.test"}, nil)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"local_access":{"domain":"local.pprbt.example.test"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	root := newRootCommand()
	root.SetOut(&output)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"--config", path, "config", "local-access", "show"})
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "domain: ppr.example.test") || strings.Contains(output.String(), "local.pprbt.example.test") {
		t.Fatalf("show reports the stale file value instead of the guard's domain: %q", output.String())
	}
}

func TestLocalAccessShowNamesTheWorkspacesOwnDomain(t *testing.T) {
	ctx := useGuardStatus(t, machineguard.RuntimeStatus{BrowserDomain: "boats.example.test", PrivateDomains: map[string]string{"home.example.com": machineguard.PrivateDomainReady, "lab.example.com": machineguard.PrivateDomainBlocked}}, nil)
	for args, want := range map[string]string{
		"":       "private domain: home.example.com (works on this computer)\nprivate domain: lab.example.com (not used yet",
		"--json": `"home.example.com":"ready"`,
	} {
		var output bytes.Buffer
		root := newRootCommand()
		root.SetOut(&output)
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(append([]string{"--config", filepath.Join(t.TempDir(), "config.json"), "config", "local-access", "show"}, strings.Fields(args)...))
		if err := root.ExecuteContext(ctx); err != nil {
			t.Fatal(err)
		}
		if got := output.String(); !strings.Contains(strings.ReplaceAll(got, ": \"", ":\""), want) || !strings.Contains(got, "boats.example.test") {
			t.Fatalf("show %s = %q", args, got)
		}
	}
}
