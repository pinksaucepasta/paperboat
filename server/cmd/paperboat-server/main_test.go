package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
)

func TestRunAdminRejectsUnknownOperation(t *testing.T) {
	err := runAdmin([]string{"usage-key", "revoke"}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "usage-key provision") {
		t.Fatalf("error = %v", err)
	}
}

func TestAdminOperatorSetupTokenIsTheRunningServers(t *testing.T) {
	t.Setenv("PAPERBOAT_OPERATOR_EMAIL", "")
	t.Setenv("PAPERBOAT_ENCRYPTION_KEY", "test-encryption-key-0123456789abcdef")
	if err := runAdmin([]string{"operator-setup-token"}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_OPERATOR_EMAIL") {
		t.Fatalf("without an operator email = %v", err)
	}
	t.Setenv("PAPERBOAT_OPERATOR_EMAIL", "ops@example.test")
	var out bytes.Buffer
	if err := runAdmin([]string{"operator-setup-token"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	want, _ := (&operatorauth.Service{BootstrapEmail: "ops@example.test", SecretKey: "test-encryption-key-0123456789abcdef"}).SetupToken()
	if strings.TrimSpace(out.String()) != want {
		t.Fatalf("printed %q, the server wants %q", out.String(), want)
	}
}

func TestServeRequiresWorkOSCredentials(t *testing.T) {
	t.Setenv("PAPERBOAT_WORKOS_CLIENT_ID", "")
	t.Setenv("PAPERBOAT_WORKOS_API_KEY", "")
	err := runServe(nil, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "PAPERBOAT_WORKOS_CLIENT_ID and PAPERBOAT_WORKOS_API_KEY") {
		t.Fatalf("serve without WorkOS credentials = %v", err)
	}
}

func TestRunAdminProvisionUsageKeyValidatesPublicKeyBeforeConfiguration(t *testing.T) {
	err := runAdmin([]string{
		"usage-key", "provision",
		"-public-key", "not-base64url!",
		"-not-before", "2026-07-22T00:00:00Z",
		"-expires-at", "2026-07-23T00:00:00Z",
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || err.Error() != "public-key must be unpadded base64url" {
		t.Fatalf("error = %v", err)
	}
}

func TestRunAdminProvisionUsageKeyValidatesTimestampsBeforeConfiguration(t *testing.T) {
	err := runAdmin([]string{
		"usage-key", "provision",
		"-public-key", strings.Repeat("A", 43),
		"-not-before", "yesterday",
		"-expires-at", "2026-07-23T00:00:00Z",
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || err.Error() != "not-before must be RFC3339" {
		t.Fatalf("error = %v", err)
	}
}

func TestVersionNamesTheSourceCommit(t *testing.T) {
	version, commit := buildinfo.Version, buildinfo.Commit
	t.Cleanup(func() { buildinfo.Version, buildinfo.Commit = version, commit })
	sha := strings.Repeat("a", 40)
	for built, want := range map[string]string{
		sha:       "paperboat-server 2026.01.02.3 (revision " + sha + ")\n",
		"unknown": "paperboat-server 2026.01.02.3\n",
	} {
		buildinfo.Version, buildinfo.Commit = "2026.01.02.3", built
		var out bytes.Buffer
		if err := run([]string{"paperboat-server", "--version"}, &out, &out); err != nil || out.String() != want {
			t.Fatalf("commit %q: %q, %v", built, out.String(), err)
		}
	}
}
