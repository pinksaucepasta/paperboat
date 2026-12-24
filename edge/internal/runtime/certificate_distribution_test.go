package runtime

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/tlscert"
	"github.com/pinksaucepasta/paperboat/shared/tlscertwire"
)

type certificateRoundTrip func(*http.Request) (*http.Response, error)

func (f certificateRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const certificateTestCredential = "certificate-worker-test-credential-0123456789"

// certificateWorker is a worker of edge_1 that holds no certificate and reaches its server through server.
func certificateWorker(t *testing.T, interval time.Duration, server certificateRoundTrip) *CertificateDistributionWorker {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	client, err := control.NewHTTPClient(control.HTTPConfig{BaseURL: "https://control.example.test", Credential: certificateTestCredential, Timeout: time.Second, Client: &http.Client{Transport: server}})
	must(err)
	_, key, err := ed25519.GenerateKey(nil)
	must(err)
	signer, err := control.NewEd25519DistributionRequestSigner(control.DistributionProofSignerConfig{PrivateKey: key, NodeID: "edge_1", ProcessEpoch: "epoch_0001"})
	must(err)
	must(client.SetDistributionRequestSigner(signer))
	distribution, err := control.NewCertificateDistributionClient(client)
	must(err)
	authenticator, err := control.NewHMACDistributionAuthenticator(certificateTestCredential)
	must(err)
	registry, err := tlscert.NewRegistry(tlscert.Config{})
	must(err)
	receiver, err := tlscert.NewDistributionReceiver(tlscert.ReceiverConfig{Registry: registry, NodeID: "edge_1", ProcessEpoch: "epoch_0001", Authenticator: authenticator})
	must(err)
	worker, err := NewCertificateDistributionWorker(CertificateDistributionWorkerConfig{Client: distribution, Receiver: receiver, NodeID: "edge_1", ProcessEpoch: "epoch_0001", Interval: interval})
	must(err)
	t.Cleanup(func() { _ = worker.Shutdown(context.Background()) })
	return worker
}

func certificatePage(t *testing.T, messages ...tlscertwire.DistributionMessage) *http.Response {
	t.Helper()
	page, err := json.Marshal(tlscertwire.DistributionPage{Version: 1, Complete: true, Messages: messages})
	if err != nil {
		t.Error(err)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(page)))}
}

// The server asks for a certificate this process does not hold to be activated. It is told that this failed, the
// error names the step and the reason, and the edge starts: only that certificate is missing.
func TestARefusedCertificateStepIsNamedAndTheEdgeStarts(t *testing.T) {
	now := time.Now().UTC()
	message := tlscertwire.DistributionMessage{Version: 1, Action: "activate", CertificateID: "certificate_1", AccountID: "account_1", TunnelID: "tunnel_1",
		DomainID: "domain_1", Hostname: "a.example.test", DomainGeneration: 1, CertificateGeneration: 1, EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_0001",
		AssignmentGeneration: 1, Fingerprint: base64.RawURLEncoding.EncodeToString(append([]byte{1}, make([]byte, 31)...)), Issuer: "test-ca",
		NotBefore: now.Add(-time.Hour), ExpiresAt: now.Add(time.Minute), CertificateExpiresAt: now.Add(time.Hour), IssuedAt: now}
	proof, err := tlscertwire.ProofMAC(message, []byte(certificateTestCredential))
	if err != nil {
		t.Fatal(err)
	}
	message.Proof = base64.RawURLEncoding.EncodeToString(proof)
	var ack tlscertwire.DistributionAck
	worker := certificateWorker(t, time.Hour, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == tlscertwire.PullPath {
			return certificatePage(t, message), nil
		}
		err := json.NewDecoder(r.Body).Decode(&ack)
		return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody}, err
	})
	if err := worker.Start(t.Context()); err != nil {
		t.Fatalf("start = %v", err)
	}
	if ack.Status != "failed" || ack.Code != "generation_conflict" {
		t.Fatalf("the server was told %q %q", ack.Status, ack.Code)
	}
	if err := worker.reconcile(t.Context()); !errors.Is(err, ErrCertificateWorkerAction) || !strings.HasPrefix(err.Error(), "certificate step refused: activate: generation_conflict\n") {
		t.Fatalf("the refused step is not named: %v", err)
	}
}

// During a hand-over neither process takes a certificate step: both have the same epoch, and a step answered by the one that
// goes would be lost. The one that serves in the end goes on.
func TestCertificatePullsStopWhileHandingOver(t *testing.T) {
	var pulls atomic.Int64
	worker := certificateWorker(t, time.Millisecond, func(*http.Request) (*http.Response, error) {
		pulls.Add(1)
		return certificatePage(t), nil
	})
	pulled := func() {
		t.Helper()
		from := pulls.Load()
		for deadline := time.Now().Add(5 * time.Second); pulls.Load() < from+3; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no pulls")
			}
		}
	}
	quiet := func(when string) {
		t.Helper()
		from := pulls.Load()
		time.Sleep(50 * time.Millisecond)
		if got := pulls.Load(); got != from {
			t.Fatalf("%d pulls %s", got-from, when)
		}
	}
	if err := worker.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	pulled()
	worker.Pause()
	quiet("while handing over")
	worker.Resume()
	worker.Resume() // an exchange that ended before the certificates were asked for
	pulled()
	if err := worker.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	worker.Resume()
	quiet("after the shutdown")

	replacement := certificateWorker(t, time.Millisecond, func(*http.Request) (*http.Response, error) {
		pulls.Add(1)
		return certificatePage(t), nil
	})
	replacement.Pause()
	before := pulls.Load()
	if err := replacement.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	quiet("by a replacement that has not taken over")
	if pulls.Load() != before {
		t.Fatal("the replacement pulled when it started")
	}
	replacement.Resume()
	pulled()
}
