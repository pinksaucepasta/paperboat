package derpquic

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	"tailscale.com/types/key"
)

func TestFenceRefusalLogsVerifiedAccountAndEndpoint(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	cert := certificate(t)
	grant := f.grant(key.NewNode().Public(), cert, "fenced-endpoint")
	if err := s.Revoke(grant.AccountID, grant.EndpointID, grant.Generation+1); err != nil {
		t.Fatal(err)
	}

	logs, err := os.CreateTemp(t.TempDir(), "refusals")
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer slog.SetDefault(previous)

	if err := f.client(address, cert, grant).Connect(t.Context()); err == nil {
		t.Fatal("fenced grant was admitted")
	}
	data, err := os.ReadFile(logs.Name())
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"relay admission refused", "code=1", "admit: fence", "account_id=" + grant.AccountID, "endpoint_id=" + grant.EndpointID} {
		if !strings.Contains(got, want) {
			t.Errorf("refusal log missing %q: %s", want, got)
		}
	}
	if strings.Contains(got, f.token(grant)) {
		t.Fatal("refusal log exposed the signed credential")
	}
}

func TestASecondConnectionOfAKeyIsLoggedOnceASecond(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	logs, err := os.CreateTemp(t.TempDir(), "shared")
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer slog.SetDefault(previous)

	k, cert := key.NewNode().Public(), certificate(t)
	grant := f.grant(k, cert, "updated-endpoint")
	for range maxRouteConnections + 1 {
		connect(t, f.client(address, cert, grant))
	}
	if got := s.Snapshot().SharedKeys; got != 1 {
		t.Fatalf("%d keys with several connections, want 1", got)
	}
	var got string
	eventually(t, func() bool {
		data, err := os.ReadFile(logs.Name())
		got = string(data)
		return err == nil && strings.Contains(got, "too many for its key")
	})
	for _, want := range []string{"relay key has several connections", "connections=2", "generation=1", "account_id=" + grant.AccountID, "endpoint_id=" + grant.EndpointID} {
		if !strings.Contains(got, want) {
			t.Errorf("log missing %q: %s", want, got)
		}
	}
	if lines := strings.Count(got, "several connections"); lines > 2 {
		t.Errorf("%d lines within a second or two: %s", lines, got)
	}
	if strings.Contains(got, k.String()) || strings.Contains(got, grant.WireGuardPublicKey) {
		t.Error("the log names the key")
	}
}
