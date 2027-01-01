// Package selfhost implements the installation-local, pinned HTTPS claim protocol.
package selfhost

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

const CodeTTL = 15 * time.Minute

var encoding = base64.RawURLEncoding.Strict()

type Component struct {
	Capability     string `json:"capability"`
	TCPPort        int    `json:"tcp_port"`
	QUICPort       int    `json:"quic_port"`
	Region         string `json:"region"`
	FailureDomain  string `json:"failure_domain"`
	UsagePublicKey string `json:"usage_public_key,omitempty"`
}
type InspectRequest struct {
	Nonce string `json:"nonce"`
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
type RegisteredComponent struct {
	Capability string `json:"capability"`
	Registration
}
type ClaimRequest struct {
	ClaimID     string                `json:"claim_id"`
	ScopeType   string                `json:"scope_type"`
	ScopeID     string                `json:"scope_id"`
	ControlURL  string                `json:"control_url"`
	Components  []RegisteredComponent `json:"components"`
	JWKS        json.RawMessage       `json:"jwks"`
	Revocations json.RawMessage       `json:"revocations,omitempty"`
}
type ReceiptComponent struct {
	Capability     string `json:"capability"`
	InstallationID string `json:"installation_id"`
	NodeID         string `json:"node_id"`
	NodeGeneration uint64 `json:"node_generation"`
}
type Receipt struct {
	ClaimID         string             `json:"claim_id"`
	ScopeType       string             `json:"scope_type"`
	ScopeID         string             `json:"scope_id"`
	InstallationKey string             `json:"installation_key"`
	Components      []ReceiptComponent `json:"components"`
	Signature       string             `json:"signature,omitempty"`
}

func sign(key ed25519.PrivateKey, value any) string {
	b, _ := json.Marshal(value)
	return encoding.EncodeToString(ed25519.Sign(key, b))
}

func CertificatePin(cert tls.Certificate) ([]byte, error) {
	if len(cert.Certificate) == 0 {
		return nil, errors.New("missing bootstrap certificate")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	return sum[:], nil
}
