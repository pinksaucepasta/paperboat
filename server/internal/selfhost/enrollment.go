package selfhost

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type EnrollRequest struct {
	Address string `json:"address"`
	Code    string `json:"code"`
	Scope   Scope  `json:"scope"`
	// ExpectRegion and ExpectCapability ("relay" or "tunnel") make the claim refuse a machine that was not installed
	// for what the owner is adding: the installer carried a region and a role, and the dialog checks it got them.
	// Both are optional; when given, the machine must advertise exactly one component and it must match.
	ExpectRegion     string `json:"expect_region,omitempty"`
	ExpectCapability string `json:"expect_capability,omitempty"`
}
type Component struct {
	Capability     string `json:"capability"`
	TCPPort        int    `json:"tcp_port"`
	QUICPort       int    `json:"quic_port"`
	Region         string `json:"region"`
	FailureDomain  string `json:"failure_domain"`
	UsagePublicKey string `json:"usage_public_key,omitempty"`
}
type Inspection struct {
	Version                      int         `json:"version"`
	Nonce                        string      `json:"nonce"`
	InstallationKey              string      `json:"installation_key"`
	Name                         string      `json:"name"`
	EndpointHost                 string      `json:"endpoint_host"`
	EndpointIPv6                 string      `json:"endpoint_ipv6,omitempty"`
	InfrastructureTLSCertificate string      `json:"infrastructure_tls_certificate"`
	ExpiresAt                    int64       `json:"expires_at"`
	Components                   []Component `json:"components"`
	Signature                    string      `json:"signature,omitempty"`
}
type Registered struct {
	InstallationID    string `json:"installation_id"`
	NodeID            string `json:"node_id"`
	RuntimeCredential string `json:"runtime_credential"`
	NodeGeneration    uint64 `json:"node_generation"`
	UsageKeyID        string `json:"usage_key_id,omitempty"`
	EdgePool          string `json:"edge_pool"`
}
type RegisteredComponent struct {
	Capability string `json:"capability"`
	Registered
}
type claimRequest struct {
	ClaimID     string                `json:"claim_id"`
	ScopeType   string                `json:"scope_type"`
	ScopeID     string                `json:"scope_id"`
	ControlURL  string                `json:"control_url"`
	Components  []RegisteredComponent `json:"components"`
	JWKS        json.RawMessage       `json:"jwks"`
	Revocations json.RawMessage       `json:"revocations,omitempty"`
}
type receiptComponent struct {
	Capability     string `json:"capability"`
	InstallationID string `json:"installation_id"`
	NodeID         string `json:"node_id"`
	NodeGeneration uint64 `json:"node_generation"`
}
type receipt struct {
	ClaimID         string             `json:"claim_id"`
	ScopeType       string             `json:"scope_type"`
	ScopeID         string             `json:"scope_id"`
	InstallationKey string             `json:"installation_key"`
	Components      []receiptComponent `json:"components"`
	Signature       string             `json:"signature,omitempty"`
}

func verifySigned(key, signature string, value any) error {
	pub, err := publicKey(key)
	if err != nil {
		return err
	}
	sig, err := base64url.Decode(signature)
	b, _ := json.Marshal(value)
	if err != nil || !ed25519.Verify(pub, b, sig) {
		return ErrUnauthorized
	}
	return nil
}
func parseCode(code string) ([]byte, string, error) {
	parts := strings.Split(code, ".")
	if len(parts) != 3 || parts[0] != "pbh1" {
		return nil, "", ErrInvalid
	}
	pin, e := base64url.Decode(parts[1])
	secret, e2 := base64url.Decode(parts[2])
	if e != nil || e2 != nil || len(pin) != 32 || len(secret) != 32 {
		return nil, "", ErrInvalid
	}
	return pin, parts[2], nil
}
func (s *Service) claimTarget(ctx context.Context, address string) (host, addressPort string, err error) {
	if address == "" || len(address) > 300 || strings.ContainsAny(address, "/@?#\\ ") {
		return "", "", ErrInvalid
	}
	host = address
	port := strconv.Itoa(edgeports.Claim)
	if h, p, e := net.SplitHostPort(address); e == nil {
		host, port = h, p
	} else if strings.Contains(address, ":") {
		if _, e = netip.ParseAddr(strings.Trim(address, "[]")); e != nil {
			return "", "", ErrInvalid
		}
		host = strings.Trim(address, "[]")
	}
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 {
		return "", "", ErrInvalid
	}
	ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if e != nil || len(ips) == 0 || len(ips) > 8 {
		return "", "", ErrUnreachable
	}
	for _, ip := range ips {
		if !s.ingressIP(ip) {
			return "", "", ErrInvalid
		}
	}
	return host, net.JoinHostPort(ips[0].String(), port), nil
}

// PinnedTransport dials address and accepts only a TLS 1.3 server certificate whose SPKI SHA-256 is pin.
func PinnedTransport(pin []byte, address string) *http.Transport {
	return &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
	}, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return ErrUnauthorized
		}
		cert := cs.PeerCertificates[0]
		sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
		if subtle.ConstantTimeCompare(sum[:], pin) != 1 || time.Now().Before(cert.NotBefore) || !time.Now().Before(cert.NotAfter) {
			return ErrUnauthorized
		}
		for _, usage := range cert.ExtKeyUsage {
			if usage == x509.ExtKeyUsageServerAuth || usage == x509.ExtKeyUsageAny {
				return nil
			}
		}
		return ErrUnauthorized
	}}}
}

type requestNodeFailure struct {
	status int
	cause  error
}

func (*requestNodeFailure) Error() string { return "self-host endpoint request failed" }

func (e *requestNodeFailure) Unwrap() []error {
	if e.cause == nil {
		return nil
	}
	return []error{e.cause}
}

func (e *requestNodeFailure) DiagnosticStatus() int { return e.status }

var errTrailingNodeResponse = errors.New("self-host endpoint returned trailing response data")

func requestNodeStatusFailure(status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrUnauthorized
	case http.StatusGone:
		return ErrExpired
	case http.StatusConflict:
		return ErrUsed
	default:
		return &requestNodeFailure{status: status}
	}
}

func requestNode(ctx context.Context, c *http.Client, target, secret string, in, out any) (returnErr error) {
	b, e := json.Marshal(in)
	if e != nil {
		return &requestNodeFailure{cause: e}
	}
	req, e := http.NewRequestWithContext(ctx, "POST", target, bytes.NewReader(b))
	if e != nil {
		return &requestNodeFailure{cause: e}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, e := c.Do(req)
	if e != nil {
		return &requestNodeFailure{cause: e}
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			returnErr = &requestNodeFailure{status: resp.StatusCode, cause: errors.Join(returnErr, closeErr)}
		}
	}()
	if resp.StatusCode != 200 {
		return requestNodeStatusFailure(resp.StatusCode)
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, (1<<20)+1))
	if err := dec.Decode(out); err != nil {
		return &requestNodeFailure{status: resp.StatusCode, cause: err}
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = errTrailingNodeResponse
		}
		return &requestNodeFailure{status: resp.StatusCode, cause: err}
	}
	return nil
}

// inspectNode retries a read-only inspection twice when the helper is briefly busy (503 "installation busy;
// retry" while its state lock is held) or the connection fails before any response, the way headscale
// retries its own startup fetches with backoff (~/ref/headscale/hscontrol/app.go:403). Claim is never retried.
func inspectNode(ctx context.Context, c *http.Client, target, secret, nonce string, out *Inspection) error {
	for attempt := 1; ; attempt++ {
		e := requestNode(ctx, c, target, secret, map[string]string{"nonce": nonce}, out)
		var failure *requestNodeFailure
		if attempt == 3 || !errors.As(e, &failure) || !retryableInspection(failure, e) {
			return e
		}
		select {
		case <-ctx.Done():
			return e
		case <-time.After(backoff.Retry(attempt, 200*time.Millisecond, time.Second)):
		}
	}
}

// retryableInspection is a helper busy with its state lock (503) or a connection that failed before any response.
// A certificate or pin failure is never transient: the endpoint is not the node the code names.
func retryableInspection(failure *requestNodeFailure, err error) bool {
	if failure.status != 0 {
		return failure.status == http.StatusServiceUnavailable
	}
	var verification *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	return !errors.Is(err, ErrUnauthorized) && !errors.As(err, &verification) && !errors.As(err, &unknown) &&
		!errors.As(err, &hostname) && !errors.As(err, &invalid)
}

// inspected is a node that proved it holds the code's identity, before anything is recorded.
type inspected struct {
	scope        Scope
	inspection   Inspection
	client       *http.Client
	target       string
	claimAddress string
	secret       string
	pin          []byte
	closeIdle    func()
}

// inspect authorizes the scope and asks the node at in.Address, over the code's pinned identity, what it is.
func (s *Service) inspect(ctx context.Context, actor string, in EnrollRequest, operator bool) (_ *inspected, returnErr error) {
	if !s.available() || s.ControlURL == "" || s.TrustDocuments == nil {
		return nil, ErrUnauthorized
	}
	scope, e := s.authorizeScope(ctx, actor, in.Scope, true, operator)
	if e != nil {
		return nil, e
	}
	if (in.ExpectRegion != "" && !validRegion(in.ExpectRegion)) || (in.ExpectCapability != "" && in.ExpectCapability != "relay" && in.ExpectCapability != "tunnel") {
		return nil, ErrInvalid
	}
	pin, secret, e := parseCode(in.Code)
	if e != nil {
		return nil, e
	}
	host, address, e := s.claimTarget(ctx, in.Address)
	claimAddress := address
	if s.DialAddress != nil {
		address, e = s.DialAddress(ctx, in.Address)
		host = "localhost"
	}
	if e != nil {
		return nil, e
	}
	transport := PinnedTransport(pin, address)
	defer func() {
		if returnErr != nil {
			transport.CloseIdleConnections()
		}
	}()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	target := (&url.URL{Scheme: "https", Host: net.JoinHostPort(host, strconv.Itoa(edgeports.Claim))}).String()
	nonce := randomToken(32)
	var inspection Inspection
	if e = inspectNode(ctx, client, target+"/v1/selfhost/inspect", secret, nonce, &inspection); e != nil {
		return nil, e
	}
	sig := inspection.Signature
	inspection.Signature = ""
	if e = verifySigned(inspection.InstallationKey, sig, inspection); e != nil {
		return nil, e
	}
	inspection.Signature = sig
	if inspection.Version != 1 || inspection.Nonce != nonce || !validLabel(inspection.Name, 80) || !s.validHost(inspection.EndpointHost) || len(inspection.Components) < 1 || len(inspection.Components) > 2 {
		return nil, ErrInvalid
	}
	block, _ := pem.Decode([]byte(inspection.InfrastructureTLSCertificate))
	if block == nil {
		return nil, ErrInvalid
	}
	cert, e := x509.ParseCertificate(block.Bytes)
	if e != nil {
		return nil, ErrInvalid
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	if subtle.ConstantTimeCompare(sum[:], pin) != 1 || cert.VerifyHostname(inspection.EndpointHost) != nil {
		return nil, ErrUnauthorized
	}
	seen := map[string]bool{}
	for _, c := range inspection.Components {
		if seen[c.Capability] || !validComponent(c) {
			return nil, ErrInvalid
		}
		seen[c.Capability] = true
		if c.Capability == "tunnel" {
			if _, e = publicKey(c.UsagePublicKey); e != nil || c.UsagePublicKey == inspection.InstallationKey {
				return nil, ErrInvalid
			}
		}
	}
	if e = checkEnrollExpectation(in, inspection); e != nil {
		return nil, e
	}
	return &inspected{scope: scope, inspection: inspection, client: client, target: target, claimAddress: claimAddress, secret: secret, pin: pin, closeIdle: transport.CloseIdleConnections}, nil
}

// CheckPorts reports, without claiming the node, whether the control plane reaches every port a global node needs.
func (s *Service) CheckPorts(ctx context.Context, actor string, in EnrollRequest, operator bool) ([]PortCheck, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	n, e := s.inspect(ctx, actor, in, operator)
	if e != nil {
		return nil, e
	}
	defer n.closeIdle()
	if s.Names == nil || n.scope.Kind != "global" {
		return nil, ErrInvalid
	}
	_, checks, e := s.nodeAddresses(ctx, n.scope, n.inspection, n.claimAddress, n.secret, n.pin)
	var failed *PortCheckError
	if errors.As(e, &failed) {
		e = nil
	}
	return checks, e
}

func (s *Service) Enroll(ctx context.Context, actor string, in EnrollRequest, operator bool) (_ []Installation, returnErr error) {
	// Inspect, port checks, publish, the nameservers serving the record (nodeServedTimeout) and the claim.
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	n, e := s.inspect(ctx, actor, in, operator)
	if e != nil {
		return nil, e
	}
	defer n.closeIdle()
	scope, inspection, client, target := n.scope, n.inspection, n.client, n.target
	addresses, _, e := s.nodeAddresses(ctx, scope, inspection, n.claimAddress, n.secret, n.pin)
	if e != nil {
		return nil, e
	}
	if addresses != nil {
		if e = s.dropReplacement(ctx, inspection.EndpointHost, ""); e != nil { // abandoned attempts on this name
			return nil, e
		}
	}
	components, claimID, created, e := s.reserve(ctx, actor, scope, inspection, n.pin, in.ExpectRegion, addresses)
	if e != nil {
		return nil, e
	}
	defer func() {
		if returnErr != nil {
			if scope.Kind == "global" && s.Names != nil && created { // a reused row may be another request's
				drop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				returnErr = errors.Join(returnErr, s.dropReplacement(drop, inspection.EndpointHost, claimID))
			}
		}
	}()
	// The record is at the provider before the claim, so the node is never registered and given to machines without it.
	// A failure here is retried with the same name.
	if addresses != nil {
		if e = s.Names.Publisher.Publish(ctx, nodeNamePublication(inspection.EndpointHost, addresses, s.now())); e != nil {
			return nil, e
		}
		if s.Names.Served != nil {
			if e = s.Names.Served(ctx, inspection.EndpointHost, addresses); e != nil {
				return nil, e
			}
		}
	}
	jwks, revocations, e := s.TrustDocuments(ctx)
	if e != nil {
		return nil, e
	}
	claim := claimRequest{ClaimID: claimID, ScopeType: scope.Kind, ScopeID: scope.ID, ControlURL: s.ControlURL, Components: components, JWKS: jwks, Revocations: revocations}
	var accepted receipt
	if e = requestNode(ctx, client, target+"/v1/selfhost/claim", n.secret, claim, &accepted); e != nil {
		return nil, e
	}
	sig := accepted.Signature
	accepted.Signature = ""
	if accepted.ClaimID != claimID || accepted.ScopeType != scope.Kind || accepted.ScopeID != scope.ID || accepted.InstallationKey != inspection.InstallationKey || len(accepted.Components) != len(components) {
		return nil, ErrUnauthorized
	}
	if e = verifySigned(accepted.InstallationKey, sig, accepted); e != nil {
		return nil, e
	}
	for idx, c := range components {
		r := accepted.Components[idx]
		if r.Capability != c.Capability || r.InstallationID != c.InstallationID || r.NodeID != c.NodeID || r.NodeGeneration != c.NodeGeneration {
			return nil, ErrUnauthorized
		}
	}
	if e = s.completeClaim(ctx, actor, scope, claimID, inspection); e != nil {
		return nil, e
	}
	// A server enrolled into one of the workspace's pair regions serves it from now on.
	if _, e = s.database.SQL().ExecContext(ctx, syncTunnelPoolSQL, scope.Kind, scope.ID); e != nil {
		return nil, portTaken(e)
	}
	return s.ListScoped(ctx, actor, scope, operator)
}
func (s *Service) reserve(ctx context.Context, actor string, scope Scope, i Inspection, pin []byte, expectRegion string, addresses []string) (registered []RegisteredComponent, resultClaimID string, created bool, returnErr error) {
	tx, e := s.database.SQL().BeginTx(ctx, nil)
	if e != nil {
		return nil, "", false, e
	}
	defer func() { returnErr = withTransactionRollbackFailure("reserve_enrollment", returnErr, tx.Rollback()) }()
	key, _ := publicKey(i.InstallationKey)
	if _, e = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, i.InstallationKey); e != nil {
		return nil, "", false, e
	}
	if e = lockTeamWrite(ctx, tx, actor, scope); e != nil {
		return nil, "", false, e
	}
	if e = lockScope(ctx, tx, scope); e != nil {
		return nil, "", false, e
	}
	// A global node's name is its DNS name, checked under a lock on the name: a workspace's server holding it refuses
	// the enrolment; a global node holding it is replaced once this one's claim verifies (supersede).
	if scope.Kind == "global" && s.Names != nil {
		if _, e = nameHolders(ctx, tx, i.EndpointHost, key); e != nil {
			return nil, "", false, e
		}
	}
	if e = checkReserveRegions(ctx, tx, scope, i, expectRegion); e != nil {
		return nil, "", false, e
	}
	var existing int
	if e = tx.QueryRowContext(ctx, `SELECT count(*) FROM paperboat.selfhost_installations WHERE installation_public_key=$1`, []byte(key)).Scan(&existing); e != nil {
		return nil, "", false, e
	}
	if existing != 0 && existing != len(i.Components) {
		return nil, "", false, ErrUsed
	}
	// Only a per-scope bound: a server-wide total would let one scope's installations refuse every other scope's.
	var scoped int
	if e = tx.QueryRowContext(ctx, `SELECT count(*) FROM paperboat.selfhost_installations WHERE state='active' AND scope_kind=$1 AND scope_id=$2`, scope.Kind, scope.ID).Scan(&scoped); e != nil {
		return nil, "", false, e
	}
	if existing == 0 && scoped+len(i.Components) > 256 {
		return nil, "", false, ErrLimit
	}
	claimID := "claim_" + randomIdentity()
	out := []RegisteredComponent{}
	for _, c := range i.Components {
		var r Registered
		var kind, id, state, oldClaim string
		var ciphertext []byte
		e = tx.QueryRowContext(ctx, `SELECT id,node_id,runtime_ciphertext,state,scope_kind,scope_id,claim_id FROM paperboat.selfhost_installations WHERE installation_public_key=$1 AND capability=$2 FOR UPDATE`, []byte(key), c.Capability).Scan(&r.InstallationID, &r.NodeID, &ciphertext, &state, &kind, &id, &oldClaim)
		if e == nil {
			if state != "active" {
				return nil, "", false, ErrRevoked
			}
			if kind != scope.Kind || id != scope.ID {
				return nil, "", false, ErrUsed
			}
			claimID = oldClaim
			r.RuntimeCredential, e = secrets.Decrypt(s.key, ciphertext)
			if e != nil {
				return nil, "", false, e
			}
			if e = tx.QueryRowContext(ctx, `SELECT 1 FROM paperboat.control_tunnel_nodes WHERE id=$1 AND tls_spki_sha256=$2 AND endpoint_host=$3 AND endpoint_tcp_port=$4 AND endpoint_quic_port=$5`, r.NodeID, pin, i.EndpointHost, c.TCPPort, c.QUICPort).Scan(&r.NodeGeneration); e != nil {
				return nil, "", false, ErrUsed
			}
			// A moved server: its name points at the new address, and the ingress there has not been verified yet.
			if moved, e := tx.ExecContext(ctx, `UPDATE paperboat.selfhost_installations SET endpoint_addresses=$2 WHERE id=$1 AND endpoint_addresses IS DISTINCT FROM $2 AND cardinality($2::text[])>0`, r.InstallationID, addresses); e != nil {
				return nil, "", false, e
			} else if n, e := moved.RowsAffected(); e != nil {
				return nil, "", false, e
			} else if n > 0 {
				if _, e = tx.ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET public_ingress_ipv4=NULL,public_ingress_ipv6=NULL,public_ingress_verified_at=NULL,public_ingress_failed_at=NULL WHERE id=$1`, r.NodeID); e != nil {
					return nil, "", false, e
				}
			}
			// The stored region is what the owner sees and what pairs name: a machine that now reports another one
			// is added again (removed first), never silently kept in the old region.
			var stored string
			if e = tx.QueryRowContext(ctx, `SELECT coalesce(region,'') FROM paperboat.control_tunnel_nodes WHERE id=$1`, r.NodeID).Scan(&stored); e != nil {
				return nil, "", false, e
			}
			if stored != c.Region {
				return nil, "", false, invalidRegion("This machine is already added in region %s but now reports region %s: remove it from its region first, then add it again.", stored, c.Region)
			}
			if c.Capability == "tunnel" {
				if e = tx.QueryRowContext(ctx, `SELECT key_id FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1 AND public_key=$2 AND revoked_at IS NULL LIMIT 1`, r.NodeID, mustPublicKey(c.UsagePublicKey)).Scan(&r.UsageKeyID); e != nil {
					return nil, "", false, e
				}
			}
			r.EdgePool = r.InstallationID
			out = append(out, RegisteredComponent{c.Capability, r})
			continue
		}
		if e != sql.ErrNoRows {
			return nil, "", false, e
		}
		if existing != 0 {
			// The key is already registered with other components (or in another scope): never add one beside them.
			return nil, "", false, ErrUsed
		}
		if !time.Unix(i.ExpiresAt, 0).After(s.now()) {
			return nil, "", false, ErrExpired
		}
		r = Registered{InstallationID: "installation_" + randomIdentity(), NodeID: "node_" + randomIdentity(), RuntimeCredential: randomToken(32), NodeGeneration: 1}
		ciphertext, e = secrets.Encrypt(s.key, r.RuntimeCredential)
		if e != nil {
			return nil, "", false, e
		}
		roles, transports := `["relay"]`, `["derp_quic","derp_wss"]`
		if c.Capability == "tunnel" {
			roles, transports = `["edge"]`, `["http3","http2"]`
		}
		now := s.now().UTC()
		_, e = tx.ExecContext(ctx, `INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,allowed_account_ids,tls_spki_sha256) VALUES($1,$2,'1.0',$3,$4,$5,$6,'registered',false,$7,$8,ARRAY(SELECT jsonb_array_elements_text($9::jsonb)),ARRAY(SELECT jsonb_array_elements_text($10::jsonb)),0,$11,$11,NULL,$12)`, r.NodeID, r.InstallationID, "", i.EndpointHost, c.TCPPort, c.QUICPort, c.Region, c.FailureDomain, roles, transports, now, pin)
		if e != nil {
			return nil, "", false, e
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,endpoint_addresses) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, r.InstallationID, r.NodeID, []byte(key), digest(r.RuntimeCredential), ciphertext, i.Name, c.Capability, scope.Kind, scope.ID, claimID, addresses)
		if e != nil {
			return nil, "", false, e
		}
		if c.Capability == "tunnel" {
			usage, _ := publicKey(c.UsagePublicKey)
			r.UsageKeyID = "shu_" + r.NodeID
			_, e = tx.ExecContext(ctx, `INSERT INTO paperboat.control_usage_verification_keys(key_id,edge_node_id,public_key,not_before,expires_at) VALUES($1,$2,$3,$4,$5)`, r.UsageKeyID, r.NodeID, []byte(usage), now.Add(-time.Minute), now.Add(365*24*time.Hour))
			if e != nil {
				return nil, "", false, e
			}
		}
		r.EdgePool = r.InstallationID
		out = append(out, RegisteredComponent{c.Capability, r})
	}
	if e = tx.Commit(); e != nil {
		return nil, "", false, e
	}
	return out, claimID, existing == 0, nil
}

// nameHolders returns the active global installations other than key's that hold host, under a lock on the name;
// ErrNodeNameTaken when a workspace's own server holds it (an operator's enrolment never replaces one).
func nameHolders(ctx context.Context, tx *sql.Tx, host string, key []byte) ([]string, error) {
	if _, e := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('selfhost-node-name:'||$1,0))`, host); e != nil {
		return nil, e
	}
	rows, e := tx.QueryContext(ctx, `SELECT x.id,x.scope_kind FROM paperboat.selfhost_installations x JOIN paperboat.control_tunnel_nodes n ON n.id=x.node_id
 WHERE x.state='active' AND n.endpoint_host=$1 AND x.installation_public_key<>$2 FOR UPDATE OF x`, host, []byte(key))
	if e != nil {
		return nil, e
	}
	var ids []string
	for rows.Next() {
		var id, kind string
		if e = rows.Scan(&id, &kind); e != nil {
			break
		}
		if kind != "global" {
			e = ErrNodeNameTaken
			break
		}
		ids = append(ids, id)
	}
	return ids, errors.Join(e, rows.Err(), rows.Close())
}

// completeClaim marks the claimed installations complete. A global node takes over its name here, in one transaction:
// the global node it replaces (a reinstall under the same name) is removed only now, after the claim verified, so a
// failed reinstall leaves the old node serving, and the name's records are updated in place, never withdrawn.
// Prior art: headscale hscontrol/db/node.go:286-310 re-registers a node in place.
func (s *Service) completeClaim(ctx context.Context, actor string, scope Scope, claimID string, i Inspection) (returnErr error) {
	tx, e := s.database.SQL().BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer func() { returnErr = withTransactionRollbackFailure("complete_claim", returnErr, tx.Rollback()) }()
	var old []string
	if scope.Kind == "global" && s.Names != nil {
		key, _ := publicKey(i.InstallationKey)
		if old, e = nameHolders(ctx, tx, i.EndpointHost, key); e != nil {
			return e
		}
	}
	var first string
	if e = tx.QueryRowContext(ctx, `SELECT coalesce(min(id),'') FROM paperboat.selfhost_installations WHERE claim_id=$1 AND scope_kind=$2 AND scope_id=$3 AND state='active' AND NOT claim_complete`, claimID, scope.Kind, scope.ID).Scan(&first); e != nil {
		return e
	}
	done, e := tx.ExecContext(ctx, `UPDATE paperboat.selfhost_installations SET claim_complete=true WHERE claim_id=$1 AND scope_kind=$2 AND scope_id=$3 AND state='active'`, claimID, scope.Kind, scope.ID)
	if e != nil {
		return e
	}
	if n, e := done.RowsAffected(); e != nil || n == 0 {
		return errors.Join(e, ErrNodeReplaced)
	}
	for _, id := range old {
		if e = removeTx(ctx, tx, id, actor, scope); e != nil {
			return e
		}
	}
	// One event for the server, whatever parts it has; a claim that is completed again writes none.
	if first != "" {
		if e = auditServer(ctx, tx, "server.enrolled", first, actor); e != nil {
			return e
		}
	}
	return tx.Commit()
}

// dropReplacement deletes never-claimed installations of host while another node holds the name: those of a failed
// enrolment (claimID), so the name stays with the node it was meant to replace and the same node can enrol again, and
// any left past the claim window (a server that stopped mid-enrolment). A completed claim matches nothing.
func (s *Service) dropReplacement(ctx context.Context, host, claimID string) error {
	_, e := s.database.SQL().ExecContext(ctx, `WITH dropped AS (DELETE FROM paperboat.selfhost_installations x USING paperboat.control_tunnel_nodes m
 WHERE m.id=x.node_id AND m.endpoint_host=$1 AND x.state='active' AND NOT x.claim_complete
 AND (x.claim_id=$2 OR x.created_at<now()-`+claimWindowSQL+`) AND EXISTS(SELECT 1 FROM paperboat.selfhost_installations o
  JOIN paperboat.control_tunnel_nodes n ON n.id=o.node_id WHERE o.state='active' AND n.endpoint_host=$1 AND o.installation_public_key<>x.installation_public_key)
 RETURNING x.node_id), keys AS (DELETE FROM paperboat.control_usage_verification_keys WHERE edge_node_id IN (SELECT node_id FROM dropped))
DELETE FROM paperboat.control_tunnel_nodes WHERE id IN (SELECT node_id FROM dropped)`, host, claimID)
	return e
}

// claimWindowSQL bounds an enrolment (Enroll's 45 s) with margin: an unclaimed installation older than it is abandoned.
const claimWindowSQL = `interval '2 minutes'`

func mustPublicKey(value string) []byte { key, _ := publicKey(value); return []byte(key) }

// validComponent bounds one advertised component.
func validComponent(c Component) bool {
	switch {
	case c.Capability != "relay" && c.Capability != "tunnel":
		return false
	case c.TCPPort < 1 || c.TCPPort > 65535 || c.QUICPort < 1 || c.QUICPort > 65535:
		return false
	case c.Capability == "tunnel" && c.TCPPort == c.QUICPort:
		return false
	}
	return validRegion(c.Region) && validLabel(c.FailureDomain, 128)
}

// enrollRole is the name a user knows a capability by, and the pbh install flag that makes one.
func enrollRole(capability string) string {
	if capability == "tunnel" {
		return "edge"
	}
	return "relay"
}

// withArticle is a role name in a sentence ("an edge", "a relay").
func withArticle(role string) string {
	if role == "edge" {
		return "an edge"
	}
	return "a " + role
}

// checkEnrollExpectation refuses a machine that is not what the claim expected, before anything is reserved: it must
// advertise exactly one component, and that component must have the expected region and role. A machine that runs both
// roles is refused as well (the dialog adds one role; the other would be enrolled unasked). The messages name regions
// and roles the machine itself reported, nothing else about it.
func checkEnrollExpectation(in EnrollRequest, i Inspection) error {
	if in.ExpectRegion == "" && in.ExpectCapability == "" {
		return nil
	}
	if len(i.Components) != 1 {
		flags := ""
		if in.ExpectCapability != "" {
			flags += " --" + enrollRole(in.ExpectCapability)
		}
		if in.ExpectRegion != "" {
			flags += " --region " + in.ExpectRegion
		}
		return invalidRegion("This machine runs both a relay and an edge, but only one is being added: run pbh install%s on it again.", flags)
	}
	c := i.Components[0]
	if in.ExpectRegion != "" && c.Region != in.ExpectRegion {
		return invalidRegion("This machine was installed for region %s, not %s: run pbh install --region %s on it again.", c.Region, in.ExpectRegion, in.ExpectRegion)
	}
	if in.ExpectCapability != "" && c.Capability != in.ExpectCapability {
		region := c.Region
		if in.ExpectRegion != "" {
			region = in.ExpectRegion
		}
		return invalidRegion("This machine was installed as %s, not %s: run pbh install --%s --region %s on it again.", withArticle(enrollRole(c.Capability)), withArticle(enrollRole(in.ExpectCapability)), enrollRole(in.ExpectCapability), region)
	}
	return nil
}

// checkReserveRegions runs under the scope lock. A claim for an expected region refuses when that region is gone (it
// was removed after the dialog opened). A component that would start a new implicit region refuses when its slug is
// another region's display name, so two regions never share a name.
func checkReserveRegions(ctx context.Context, tx *sql.Tx, scope Scope, i Inspection, expectRegion string) error {
	if scope.Kind == "global" {
		// Paperboat's own node: its install region is an operator region (created enabled on first use), which puts it
		// in that region's serving set, wildcard DNS and drains.
		for _, c := range i.Components {
			var enabled bool
			if err := tx.QueryRowContext(ctx, `INSERT INTO paperboat.operator_regions(id,display_name) VALUES($1,$1) ON CONFLICT (id) DO UPDATE SET id=EXCLUDED.id RETURNING enabled`, c.Region).Scan(&enabled); err != nil {
				var refused *pgconn.PgError
				if errors.As(err, &refused) && refused.ConstraintName == "operator_regions_label" {
					return invalidRegion("Region %s cannot be created: a tunnel or another region already has this name. Run pbh install --region with another region.", c.Region)
				}
				return err
			}
			if !enabled {
				return invalidRegion("Region %s is disabled: enable it in the admin panel, or run pbh install --region with another region.", c.Region)
			}
		}
		return nil
	}
	if expectRegion != "" {
		known, _, err := regionKnown(ctx, tx, scope, expectRegion)
		if err != nil {
			return err
		}
		if !known {
			return invalidRegion("Region %s was removed: create it again, then add this machine.", expectRegion)
		}
		return nil
	}
	for _, c := range i.Components {
		known, _, err := regionKnown(ctx, tx, scope, c.Region)
		if err != nil || known {
			return err
		}
		taken, err := readRegionTaken(ctx, tx, scope)
		if err != nil {
			return err
		}
		if owner, found := taken.nameOwner(c.Region, c.Region); found {
			return invalidRegion("Region %s is already the name of another region: rename that region, or run pbh install --region with another name on this machine.", owner)
		}
	}
	return nil
}
