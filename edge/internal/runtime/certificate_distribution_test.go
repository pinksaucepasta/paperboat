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
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/tlscert"
	"github.com/pinksaucepasta/paperboat/shared/tlscertwire"
)

type certificateRoundTrip func(*http.Request) (*http.Response, error)

func (f certificateRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The server asks for a certificate this process does not hold to be activated. The start must fail, never go on without the
// certificate, and its error must name the step and the reason: the log said only that some action failed.
func TestARefusedCertificateStepEndsTheStartAndIsNamed(t *testing.T) {
	const credential = "certificate-worker-test-credential-0123456789"
	now := time.Now().UTC()
	message := tlscertwire.DistributionMessage{Version: 1, Action: "activate", CertificateID: "certificate_1", AccountID: "account_1", TunnelID: "tunnel_1",
		DomainID: "domain_1", Hostname: "a.example.test", DomainGeneration: 1, CertificateGeneration: 1, EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_0001",
		AssignmentGeneration: 1, Fingerprint: base64.RawURLEncoding.EncodeToString(append([]byte{1}, make([]byte, 31)...)), Issuer: "test-ca",
		NotBefore: now.Add(-time.Hour), ExpiresAt: now.Add(time.Minute), CertificateExpiresAt: now.Add(time.Hour), IssuedAt: now}
	proof, err := tlscertwire.ProofMAC(message, []byte(credential))
	if err != nil {
		t.Fatal(err)
	}
	message.Proof = base64.RawURLEncoding.EncodeToString(proof)
	page, err := json.Marshal(tlscertwire.DistributionPage{Version: 1, Complete: true, Messages: []tlscertwire.DistributionMessage{message}})
	if err != nil {
		t.Fatal(err)
	}
	var ack tlscertwire.DistributionAck
	client, err := control.NewHTTPClient(control.HTTPConfig{BaseURL: "https://control.example.test", Credential: credential, Timeout: time.Second, Client: &http.Client{Transport: certificateRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == tlscertwire.PullPath {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(page)))}, nil
		}
		err := json.NewDecoder(r.Body).Decode(&ack)
		return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody}, err
	})}})
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := control.NewEd25519DistributionRequestSigner(control.DistributionProofSignerConfig{PrivateKey: key, NodeID: "edge_1", ProcessEpoch: "epoch_0001"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetDistributionRequestSigner(signer); err != nil {
		t.Fatal(err)
	}
	distribution, err := control.NewCertificateDistributionClient(client)
	if err != nil {
		t.Fatal(err)
	}
	authenticator, err := control.NewHMACDistributionAuthenticator(credential)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := tlscert.NewRegistry(tlscert.Config{})
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := tlscert.NewDistributionReceiver(tlscert.ReceiverConfig{Registry: registry, NodeID: "edge_1", ProcessEpoch: "epoch_0001", Authenticator: authenticator})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := NewCertificateDistributionWorker(CertificateDistributionWorkerConfig{Client: distribution, Receiver: receiver, NodeID: "edge_1", ProcessEpoch: "epoch_0001", Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Shutdown(context.Background()) })
	err = worker.Start(t.Context())
	if !errors.Is(err, ErrCertificateWorkerAction) || !strings.HasPrefix(err.Error(), "certificate step refused: activate: generation_conflict\n") {
		t.Fatalf("start = %v", err)
	}
	if ack.Status != "failed" || ack.Code != "generation_conflict" {
		t.Fatalf("the server was told %q %q", ack.Status, ack.Code)
	}
}
