package httpapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/inspectaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
	"github.com/pinksaucepasta/paperboat/server/internal/previewattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/testauth"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

type inspectorLinkedAuthority struct {
	Signer          *mint.Provider
	Enrollment      *controlplane.EnrollmentService
	MachineVerifier previewattachment.MachineProofVerifier
	EdgeService     *controlplane.EdgeService
	TLSConfig       *tls.Config
	Descriptor      map[string]any
}

// newInspectorLinkedAuthority extends the browser fixture with actual renewable
// machine credentials, node authentication and live carrier assignment rows.
// Private material is returned only for the caller's 0600 fixture descriptor.
func newInspectorLinkedAuthority(t *testing.T, database *db.DB, now time.Time, suffix, owner, lease, tunnel, route, node string) *inspectorLinkedAuthority {
	t.Helper()
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	machine, environment, epoch := "mch_ih_"+suffix, "env_ih_"+suffix, "epoch-ih-"+suffix
	seed := sha256.Sum256([]byte("inspector-http-key:" + suffix))
	private := ed25519.NewKeyFromSeed(seed[:])
	public := private.Public().(ed25519.PublicKey)
	thumb := sha256.Sum256(public)
	origin := os.Getenv("PAPERBOAT_INSPECTOR_FIXTURE_ORIGIN_ADDRESS")
	if origin == "" {
		origin = "127.0.0.1:31323"
	}
	host, _, err := net.SplitHostPort(origin)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		t.Fatal("linked origin must be literal loopback")
	}
	exec(`UPDATE paperboat.tunnel_routes SET origin_address=$1 WHERE tunnel_id=$2`, origin, lease)
	exec(`UPDATE paperboat.runtime_carrier_attachments SET expires_at=$1 WHERE machine_id=$2 AND edge_node_id=$3`, now.Add(time.Hour), machine, node)
	exec(`UPDATE paperboat.tunnel_routes SET origin_address=$1 WHERE id=$2`, origin, route)
	exec(`UPDATE paperboat.tunnels SET created_by_host_id=$1 WHERE id=$2`, machine, tunnel)
	exec(`UPDATE paperboat.control_tunnel_nodes SET registry_expires_at=$1,region='test',failure_domain='test',roles=ARRAY['edge'],transports=ARRAY['http3','http2'],capacity_observed_at=now() WHERE id=$2`, now.Add(time.Hour), node)
	operation, jti := "mc_ir_"+suffix, "mcc_ir_"+suffix
	exec(`INSERT INTO paperboat.machine_control_renewals(operation_id,machine_id,installation_generation,credential_jti,issued_at,expires_at,session_generation) VALUES($1,$2,1,$3,$4,$5,1)`, operation, machine, jti, now, now.Add(time.Hour))
	exec(`INSERT INTO paperboat.machine_control_sessions(machine_id,installation_generation,session_generation,operation_id,credential_jti,issued_at,expires_at) VALUES($1,1,1,$2,$3,$4,$5)`, machine, operation, jti, now, now.Add(time.Hour))
	signer, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://inspector-linked.test"
	token, err := signer.SignCredential(mint.CredentialInput{Issuer: issuer, Audience: "paperboat-control", Subject: machine, JTI: jti, IssuedAt: now, ExpiresAt: now.Add(time.Hour), CredentialClass: "machine_control", Scopes: []string{"machine:connect", "machine:renew"}, EnvironmentID: environment, MachineID: machine, UserID: owner, KeyThumbprint: "sha256:" + base64.RawURLEncoding.EncodeToString(thumb[:]), InstallationGeneration: 1, SessionGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = signer.VerifyCredential(token, issuer, "machine_control", time.Now().UTC()); err != nil {
		t.Fatalf("minted machine credential self-check: %v", err)
	}
	enrollment := controlplane.NewEnrollmentService(database, signer, audit.NewWriter(database), issuer, "")
	verifier, err := NewPreviewAttachmentMachineProofVerifier(enrollment)
	if err != nil {
		t.Fatal(err)
	}
	insertEngineTunnelCarrier(t, database, owner, machine, tunnel, route, node, epoch, suffix)
	var previewEndpoint, tunnelEndpoint string
	if err = database.SQL().QueryRowContext(ctx, `SELECT p.stable_endpoint,t.stable_endpoint FROM paperboat.tunnels p CROSS JOIN paperboat.tunnels t WHERE p.id=$1 AND t.id=$2`, lease, tunnel).Scan(&previewEndpoint, &tunnelEndpoint); err != nil {
		t.Fatal(err)
	}
	previewURL, _ := url.Parse(previewEndpoint)
	tunnelURL, _ := url.Parse(tunnelEndpoint)
	tlsPublic, tlsPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatal(err)
	}
	certTemplate := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Paperboat linked inspector test"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, IsCA: true, BasicConstraintsValid: true, DNSNames: []string{"localhost", "edge.example.test", previewURL.Hostname(), tunnelURL.Hostname()}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}}
	certDER, err := x509.CreateCertificate(rand.Reader, certTemplate, certTemplate, tlsPublic, tlsPrivate)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(tlsPrivate)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	tlsPair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(certDER)
	spki := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	pin := fmt.Sprintf("sha256:%x", spki)
	exec(`UPDATE paperboat.control_tunnel_nodes SET carrier_server_spki_sha256=$1,carrier_server_certificate_chain_pem=$2 WHERE id=$3`, pin, string(certPEM), node)
	exec(`UPDATE paperboat.runtime_carrier_attachments SET admission=jsonb_set(jsonb_set(admission,'{binding,edge_carrier_server_spki_sha256}',to_jsonb($1::text)),'{binding,edge_carrier_server_certificate_chain_pem}',to_jsonb($2::text)) WHERE machine_id=$3 AND edge_node_id=$4`, pin, string(certPEM), machine, node)
	edgeSecret := make([]byte, 32)
	if _, err = rand.Read(edgeSecret); err != nil {
		t.Fatal(err)
	}
	edgeCredential := base64.RawURLEncoding.EncodeToString(edgeSecret)
	service := inspectaccess.NewService(database)
	access := func(kind, resource, routeID string) inspectaccess.AccessResult {
		t.Helper()
		credential, e := service.Issue(ctx, inspectaccess.IssueRequest{AccountID: owner, ResourceKind: kind, ResourceID: resource, RouteID: routeID, Action: "inspect", TTL: time.Minute})
		if e != nil {
			t.Fatal(e)
		}
		out, e := service.ResolveAccess(ctx, inspectaccess.AccessRequest{AccountID: owner, Token: credential.Token, ResourceKind: kind, ResourceID: resource, RouteID: routeID, Action: "inspect", Transport: "edge"})
		if e != nil {
			t.Fatal(e)
		}
		if e = service.RevokeCredential(ctx, owner, credential.CredentialID); e != nil {
			t.Fatal(e)
		}
		return out
	}
	previewAccess, tunnelAccess := access("tunnel", lease, testutil.LeasedTunnel{ID: lease}.Route()), access("tunnel", tunnel, route)
	// F1 follow-up: a draining edge keeps resolving temporary and lasting tunnels' inspect access until its drain deadline
	// (plain drain and a drain-move's 90 s alike), refuses after it, and resolves again once back to ready.
	resolveBoth := func() (error, error) {
		t.Helper()
		var errs [2]error
		for i, k := range [][3]string{{"tunnel", lease, testutil.LeasedTunnel{ID: lease}.Route()}, {"tunnel", tunnel, route}} {
			credential, e := service.Issue(ctx, inspectaccess.IssueRequest{AccountID: owner, ResourceKind: k[0], ResourceID: k[1], RouteID: k[2], Action: "inspect", TTL: time.Minute})
			if e != nil {
				t.Fatal(e)
			}
			_, errs[i] = service.ResolveAccess(ctx, inspectaccess.AccessRequest{AccountID: owner, Token: credential.Token, ResourceKind: k[0], ResourceID: k[1], RouteID: k[2], Action: "inspect", Transport: "edge"})
			_ = service.RevokeCredential(ctx, owner, credential.CredentialID)
		}
		return errs[0], errs[1]
	}
	for _, grace := range []string{"10 minutes", "90 seconds"} {
		exec(`UPDATE paperboat.control_tunnel_nodes SET state='draining',ready=false,drain_deadline=now()+$2::interval,last_heartbeat_at=now() WHERE id=$1`, node, grace)
		if pe, te := resolveBoth(); pe != nil || te != nil {
			t.Fatalf("draining edge (deadline in %s) refused inspect access: temporary=%v lasting=%v", grace, pe, te)
		}
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET drain_deadline=now()-interval '1 second' WHERE id=$1`, node)
	if pe, te := resolveBoth(); pe == nil || te == nil {
		t.Fatalf("drained edge resolved inspect access after the deadline: temporary=%v lasting=%v", pe, te)
	}
	exec(`UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,drain_deadline=NULL,last_heartbeat_at=now() WHERE id=$1`, node)
	if pe, te := resolveBoth(); pe != nil || te != nil {
		t.Fatalf("inspect access not restored after the edge returned to ready: temporary=%v lasting=%v", pe, te)
	}
	lifetime, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-lifetime.Done():
				return
			case <-tick.C:
				_, _ = database.SQL().ExecContext(lifetime, `UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now(),capacity_observed_at=now() WHERE id=$1`, node)
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_, _ = database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.machine_control_sessions WHERE machine_id=$1`, machine)
		_, _ = database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.machine_control_renewals WHERE machine_id=$1`, machine)
	})
	// The fixture's edge credential is bound to its node: node routes refuse the shared one.
	edgeService := controlplane.NewEdgeService(database, "inspector-fixture-shared-credential-0123456789")
	edgeService.SetNodeCredentials(fixtureNodeCredential{credential: edgeCredential, node: node})
	return &inspectorLinkedAuthority{Signer: signer, Enrollment: enrollment, MachineVerifier: verifier, EdgeService: edgeService, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{tlsPair}}, Descriptor: map[string]any{"FixtureExpiresAt": now.Add(time.Hour), "OwnerAccountID": owner, "MachineID": machine, "EnvironmentID": environment, "MachineGeneration": 1, "MachineToken": token, "MachinePrivateKey": base64.RawURLEncoding.EncodeToString(private), "MachinePublicKey": base64.RawURLEncoding.EncodeToString(public), "MachineThumbprint": base64.RawURLEncoding.EncodeToString(thumb[:]), "EdgeNodeID": node, "EdgeProcessEpoch": epoch, "EdgeCredential": edgeCredential, "TLSCertificatePEM": string(certPEM), "TLSPrivateKeyPEM": string(keyPEM), "OriginAddress": origin, "PreviewAccess": previewAccess, "TunnelAccess": tunnelAccess, "PreviewCarrier": previewAccess.Carrier, "TunnelCarrier": tunnelAccess.Carrier, "PreviewEndpoint": previewEndpoint, "TunnelEndpoint": tunnelEndpoint}}
}

func TestInspectorLinkedAuthorityProductionPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	now := time.Now().UTC()
	suffix := fmt.Sprint(now.UnixNano())
	owner, _, lease, tunnel, route, node := inspectorHTTPFixture(t, t.Context(), database, now, suffix)
	linked := newInspectorLinkedAuthority(t, database, now, suffix, owner, lease, tunnel, route, node)
	authService := auth.NewService(database, audit.NewWriter(database), testauth.FakeWorkOSVerifier{}, []string{"inspector-linked-session-key"}, true, "https://login.example.test")
	opts := Options{Config: config.Default(), Auth: authService, EdgeControl: linked.EdgeService.Handler(), Inspector: &InspectorHandlers{Access: inspectaccess.NewService(database), Machine: linked.MachineVerifier}}
	configureInspectorNativeAuthority(t, database, linked, "https://inspector-linked.test", &opts)
	router := NewRouter(opts)
	server := httptest.NewUnstartedServer(router)
	server.TLS = linked.TLSConfig
	server.StartTLS()
	t.Cleanup(server.Close)
	grant, err := inspectaccess.NewService(database).Issue(t.Context(), inspectaccess.IssueRequest{AccountID: owner, ResourceKind: "tunnel", ResourceID: lease, RouteID: testutil.LeasedTunnel{ID: lease}.Route(), Action: "inspect", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"credential_token": grant.Token, "resource_kind": "tunnel", "resource_id": lease, "route_id": testutil.LeasedTunnel{ID: lease}.Route(), "action": "inspect"})
	digest := sha256.Sum256(body)
	issued := time.Now().UTC()
	proofBody, _ := json.Marshal(map[string]any{"machine_id": linked.Descriptor["MachineID"], "environment_id": linked.Descriptor["EnvironmentID"], "installation_generation": 1, "operation_id": "inspector-proof-" + suffix, "nonce": proofTestNonce(), "method": "POST", "path": "/v1/inspector/authorize", "body_sha256": base64.RawURLEncoding.EncodeToString(digest[:]), "issued_at": issued, "expires_at": issued.Add(time.Minute)})
	private, _ := base64.RawURLEncoding.DecodeString(linked.Descriptor["MachinePrivateKey"].(string))
	proof, _ := json.Marshal(map[string]string{"alg": "EdDSA", "payload": base64.RawURLEncoding.EncodeToString(proofBody), "signature": base64.RawURLEncoding.EncodeToString(ed25519.Sign(ed25519.PrivateKey(private), proofBody))})
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/inspector/authorize", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+linked.Descriptor["MachineToken"].(string))
	req.Header.Set("X-Paperboat-Machine-Identity", linked.Descriptor["MachineToken"].(string))
	req.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("production machine-proof inspector authorization status=%d", response.StatusCode)
	}
	edgeBody, _ := json.Marshal(map[string]string{"credential_token": grant.Token, "resource_kind": "tunnel", "resource_id": lease, "route_id": testutil.LeasedTunnel{ID: lease}.Route(), "action": "inspect", "edge_node_id": node, "process_epoch": "epoch-ih-" + suffix})
	for _, allowed := range []bool{true, false} {
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/edge/inspector/access", bytes.NewReader(edgeBody))
		req.Header.Set("Content-Type", "application/json")
		secret := linked.Descriptor["EdgeCredential"].(string)
		if !allowed {
			secret = "denied"
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("X-Paperboat-Edge-Node-ID", node)
		req.Header.Set("X-Paperboat-Edge-Process-Epoch", "epoch-ih-"+suffix)
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		want := http.StatusOK
		if !allowed {
			want = http.StatusUnauthorized
		}
		if response.StatusCode != want {
			t.Fatalf("production edge auth allowed=%v status=%d", allowed, response.StatusCode)
		}
	}
}

type fixtureNodeCredential struct{ credential, node string }

func (f fixtureNodeCredential) RuntimeNode(_ context.Context, credential string) (string, error) {
	if credential == f.credential {
		return f.node, nil
	}
	return "", nodeauth.ErrNotFound
}
func (fixtureNodeCredential) RuntimeCredential(context.Context, string) (string, error) {
	return "", nodeauth.ErrNotFound
}
func (fixtureNodeCredential) IsSelfHosted(context.Context, string) (bool, error) { return false, nil }
