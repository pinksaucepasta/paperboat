package tunnel

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

// G-13: the first SSH after the previous native runtime ended rebuilt the runtime while holding nativeMu, and closing
// the old runtime (or registering the new one) stalled with no regard for the dial's context. The stream open never
// returned, nothing reached the client, and OpenSSH timed out during the banner exchange. A caller must get its own
// context's error back on time, and the rebuild must go on for the next attempt.
func TestNativeRuntimeRebuildDoesNotHoldCallersPastTheirContext(t *testing.T) {
	issuer, accountID, endpointID := "https://api.example.test", "account_connected", "cli_connected"
	identity, _, _ := connectedEndpointAuthority(t, connectedStore(t), issuer, accountID, endpointID, "machine_connected")
	defer identity.Clear()
	// The previous runtime belongs to another endpoint, so this open replaces it; its Close waits on a run that
	// ignores cancellation until the test lets it end.
	previousBound := nativeRuntimeBuildTimeout
	nativeRuntimeBuildTimeout = time.Second // the fixture server never registers; the build ends at its own bound
	t.Cleanup(func() { nativeRuntimeBuildTimeout = previousBound })
	oldRunEnded := make(chan struct{})
	// A real (idle) owner, so the old code's Close gets past it and parks on the run, as in G-13.
	networkAuthority, err := tailnet.NewAuthority(tailnet.AuthorityOptions{Store: connectedStore(t), Issuer: issuer, Self: tailnet.NetworkBinding{AccountID: accountID, EndpointID: endpointID, Role: "cli", EndpointGeneration: identity.LocalCertificate.Claims.Generation, QUICCertificateFingerprint: identity.LocalCertificate.Fingerprint(), QUICPublicKey: base64.RawURLEncoding.EncodeToString(identity.LocalCertificate.Claims.QUICPublicKey)}, Keys: connectedNetworkKeys{public: identity.RootPublic}})
	if err != nil {
		t.Fatal(err)
	}
	defer networkAuthority.Close()
	owner, err := native.NewOwner(native.Config{Authority: networkAuthority, TLS: &tls.Config{Certificates: []tls.Certificate{{}}}})
	if err != nil {
		t.Fatal(err)
	}
	previous := &cliNativeRuntime{accountID: accountID, endpointID: "cli_previous", owner: owner, cancel: func() {}, done: oldRunEnded}
	peer := &PeerTerminalTunnel{nativeRuntime: previous, config: PeerTerminalConfig{Issuer: issuer, Store: connectedStore(t), Auth: &rotatingNativeAuth{token: "fixture-token"}, HTTPClient: &http.Client{Transport: substrateTransport(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"peer_network_unavailable","message":"unavailable"}}`))}, nil
	})}}}
	t.Cleanup(func() {
		select {
		case <-oldRunEnded:
		default:
			close(oldRunEnded)
		}
		peer.nativeBuilds.Wait()
	})
	for attempt := 1; attempt <= 2; attempt++ {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		returned := make(chan error, 1)
		started := time.Now()
		go func() {
			_, _, err := peer.acquireNativeRuntime(ctx, accountID, endpointID, identity, nil)
			returned <- err
		}()
		select {
		case err := <-returned:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("attempt %d: err = %v, want the caller's deadline", attempt, err)
			}
			if took := time.Since(started); took > time.Second {
				t.Fatalf("attempt %d returned after %s, want about its 200 ms context", attempt, took)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("attempt %d is still parked behind the stalled rebuild (G-13)", attempt)
		}
		cancel()
	}
	// Once the old runtime ends, the same build carries on and finishes (here it fails to register against the
	// fixture): no caller had to wait it out, and the next open starts from a settled state.
	close(oldRunEnded)
	deadline := time.Now().Add(5 * time.Second)
	for {
		peer.nativeMu.Lock()
		building := peer.nativeBuild != nil
		peer.nativeMu.Unlock()
		if !building {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the rebuild did not finish after the old runtime ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
