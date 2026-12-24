package tunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// The phone removes an account's keys right after closing its tunnel. A registration still running then stored new ones
// in the removed folder: Close ends it and waits for it, and none starts afterwards.
func TestCloseWaitsForARunningRegistration(t *testing.T) {
	const issuer = "https://api.example.test"
	store := connectedStore(t)
	if err := store.Save(config.Profile{Issuer: issuer, Account: config.Account{ID: "account_close"}, CLIClientSessionID: "cli_close", AccessExpiresAt: time.Now().Add(time.Hour)}, config.Credential{AccessToken: "token", RefreshToken: "refresh"}); err != nil {
		t.Fatal(err)
	}
	asked, ended, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var ask, end sync.Once
	// The registration asks for two things at once: every request is held, or it would end without the held one.
	client := &http.Client{Transport: substrateTransport(func(request *http.Request) (*http.Response, error) {
		ask.Do(func() { close(asked) })
		<-request.Context().Done()
		end.Do(func() { close(ended) })
		<-release
		return nil, errors.New("offline")
	})}
	peer, err := NewPeerTerminalTunnel(PeerTerminalConfig{Issuer: issuer, Store: store, Auth: &rotatingNativeAuth{token: "token"}, HTTPClient: client, TLS: &tls.Config{MinVersion: tls.VersionTLS13}})
	if err != nil {
		t.Fatal(err)
	}
	registered, closed := make(chan error, 1), make(chan struct{})
	go func() { registered <- peer.RegisterNetwork(context.Background()) }()
	wait := func(what string, done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal(what)
		}
	}
	wait("the registration asked nothing", asked)
	go func() { _ = peer.Close(); close(closed) }()
	wait("Close did not end the registration", ended)
	select {
	case <-closed:
		t.Error("Close returned while the registration still ran")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	wait("Close did not return", closed)
	if err := <-registered; err == nil {
		t.Error("the ended registration succeeded")
	}
	if err := peer.RegisterNetwork(context.Background()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("a registration after Close: %v, want net.ErrClosed", err)
	}
}
