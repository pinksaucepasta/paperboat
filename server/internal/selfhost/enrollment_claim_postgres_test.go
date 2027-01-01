package selfhost

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClaimNode is a server that speaks the real claim protocol over real pinned TLS: it signs its inspection with an
// installation key and its receipt likewise, advertising whatever components the test sets. It stands in for pbh where
// a test needs to choose the region and the roles the machine reports.
type fakeClaimNode struct {
	host, ipv6   string // reported endpoint host ("" is 93.184.216.35) and public IPv6
	server       *httptest.Server
	installation ed25519.PrivateKey
	pin          []byte
	certPEM      string
	secret       string
	name         string
	components   []Component
	inspects     atomic.Int32
	claims       atomic.Int32
}

func newFakeClaimNode(t *testing.T, name string, components ...Component) *fakeClaimNode {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tlsKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "fake-claim-node"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("93.184.216.35"), net.ParseIP("93.184.216.37"), net.ParseIP("93.184.216.38")}, DNSNames: []string{"*.nodes.example.test"}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &tlsKey.PublicKey, tlsKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	n := &fakeClaimNode{installation: key, pin: sum[:], name: name, components: components, secret: base64.RawURLEncoding.EncodeToString(randomBytes(32)),
		certPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/selfhost/inspect", n.inspect)
	mux.HandleFunc("POST /v1/selfhost/claim", n.claim)
	n.server = httptest.NewUnstartedServer(mux)
	n.server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: tlsKey}}, MinVersion: tls.VersionTLS13}
	n.server.StartTLS()
	t.Cleanup(n.server.Close)
	return n
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func (n *fakeClaimNode) installationKey() string {
	return base64.RawURLEncoding.EncodeToString(n.installation.Public().(ed25519.PublicKey))
}

// code is the enrollment code the owner pastes.
func (n *fakeClaimNode) code() string {
	return "pbh1." + base64.RawURLEncoding.EncodeToString(n.pin) + "." + n.secret
}

func (n *fakeClaimNode) authorized(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "Bearer "+n.secret {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func (n *fakeClaimNode) sign(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(ed25519.Sign(n.installation, b))
}

func (n *fakeClaimNode) inspect(w http.ResponseWriter, r *http.Request) {
	if !n.authorized(w, r) {
		return
	}
	n.inspects.Add(1)
	var in struct {
		Nonce string `json:"nonce"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	host := n.host
	if host == "" {
		host = "93.184.216.35"
	}
	inspection := Inspection{Version: 1, Nonce: in.Nonce, InstallationKey: n.installationKey(), Name: n.name, EndpointHost: host, EndpointIPv6: n.ipv6, InfrastructureTLSCertificate: n.certPEM,
		ExpiresAt: time.Now().Add(time.Hour).Unix(), Components: append([]Component(nil), n.components...)}
	inspection.Signature = n.sign(inspection)
	_ = json.NewEncoder(w).Encode(inspection)
}

func (n *fakeClaimNode) claim(w http.ResponseWriter, r *http.Request) {
	if !n.authorized(w, r) {
		return
	}
	n.claims.Add(1)
	var in claimRequest
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	out := receipt{ClaimID: in.ClaimID, ScopeType: in.ScopeType, ScopeID: in.ScopeID, InstallationKey: n.installationKey()}
	for _, c := range in.Components {
		out.Components = append(out.Components, receiptComponent{Capability: c.Capability, InstallationID: c.InstallationID, NodeID: c.NodeID, NodeGeneration: c.NodeGeneration})
	}
	out.Signature = n.sign(out)
	_ = json.NewEncoder(w).Encode(out)
}

func fakeRelay(region string) Component {
	return Component{Capability: "relay", TCPPort: 443, QUICPort: 3478, Region: region, FailureDomain: "rack-a"}
}

func fakeEdge(region string) Component {
	_, usage, _ := ed25519.GenerateKey(rand.Reader)
	return Component{Capability: "tunnel", TCPPort: 8444, QUICPort: 8445, Region: region, FailureDomain: "rack-a",
		UsagePublicKey: base64.RawURLEncoding.EncodeToString(usage.Public().(ed25519.PublicKey))}
}

type enrollFixture struct {
	*drainFixture
	owner string
}

func newEnrollFixture(t *testing.T) *enrollFixture {
	f := newDrainFixture(t)
	f.service.ControlURL = "https://control.example.test"
	f.service.TrustDocuments = func(context.Context) ([]byte, []byte, error) {
		return json.RawMessage(`{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"claim-test","x":"dGVzdA"}]}`), json.RawMessage(`{"version":1,"revocations":[]}`), nil
	}
	return &enrollFixture{drainFixture: f, owner: f.user("owner")}
}

// enroll claims node for the owner without a join token, as Paperboat's own nodes are. The address override confines the real connection to
// the fake node's listener.
func (f *enrollFixture) enroll(node *fakeClaimNode) ([]Installation, error) {
	f.service.DialAddress = func(context.Context, string) (string, error) { return node.server.Listener.Addr().String(), nil }
	installs, err := f.service.Enroll(f.t.Context(), f.owner, EnrollRequest{Address: node.server.Listener.Addr().String(), Code: node.code(), Scope: Scope{Kind: "account", ID: f.owner}}, false)
	f.t.Cleanup(func() { f.forget(node) })
	return installs, err
}

// forget deletes what a claim of node left.
func (f *enrollFixture) forget(node *fakeClaimNode) {
	key, _ := publicKey(node.installationKey())
	f.exec(`WITH gone AS (DELETE FROM paperboat.selfhost_installations WHERE installation_public_key=$1 RETURNING node_id),
 keys AS (DELETE FROM paperboat.control_usage_verification_keys WHERE edge_node_id IN (SELECT node_id FROM gone)) DELETE FROM paperboat.control_tunnel_nodes WHERE id IN (SELECT node_id FROM gone)`, []byte(key))
}

func (f *enrollFixture) installationCount(node *fakeClaimNode) (n int) {
	f.t.Helper()
	key, _ := publicKey(node.installationKey())
	if err := f.store.SQL().QueryRowContext(f.t.Context(), `SELECT count(*) FROM paperboat.selfhost_installations WHERE installation_public_key=$1`, []byte(key)).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *enrollFixture) storedRegion(node string) (region string) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(f.t.Context(), `SELECT region FROM paperboat.control_tunnel_nodes WHERE id=$1`, node).Scan(&region); err != nil {
		f.t.Fatal(err)
	}
	return region
}

func TestEnrollReuseComparesStoredRegion(t *testing.T) {
	f := newEnrollFixture(t)
	node := newFakeClaimNode(t, "Moving relay", fakeRelay("home-lab"))
	installs, err := f.enroll(node)
	if err != nil || len(installs) != 1 {
		t.Fatalf("first claim: %v", err)
	}
	// The same machine, same region: a retry of the claim (receipt lost) still succeeds.
	if again, err := f.enroll(node); err != nil || len(again) != 1 || again[0].InstallationID != installs[0].InstallationID {
		t.Fatalf("retry in the same region: %+v %v", again, err)
	}
	// The machine now reports another region (reinstalled with --region garage): the stored one is what pairs name and
	// the owner sees, so reuse refuses, and the stored region is unchanged.
	node.components = []Component{fakeRelay("garage")}
	if _, err = f.enroll(node); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "already added and now reports region garage") || strings.Contains(err.Error(), "home-lab") {
		t.Fatalf("reuse with another region: %v", err)
	}
	if got := f.storedRegion(installs[0].NodeID); got != "home-lab" {
		t.Fatalf("stored region changed to %q", got)
	}
	if f.installationCount(node) != 1 {
		t.Fatalf("installations=%d", f.installationCount(node))
	}
}
