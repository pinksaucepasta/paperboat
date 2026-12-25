package tunnellease

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"strings"
	"time"
)

var (
	ErrAttachmentClientInvalid = errors.New("invalid carrier attachment client")
	ErrAttachmentBinding       = errors.New("carrier attachment binding is invalid")
)

// Binding is the server-authenticated identity and generation projection.
// It contains no bearer, private-key, or renewable credential material.
type Binding struct {
	AccountID                            string
	ResourceID                           string // the temporary tunnel; TunnelID names its carrier
	OperationID                          string
	HostID                               string
	LeaseGeneration                      uint64
	TunnelID                             string
	ConnectorID                          string
	SessionID                            string
	ProcessGeneration                    uint64
	ConfigGeneration                     uint64
	RouteID                              string
	RouteGeneration                      uint64
	EdgeNodeID                           string
	EdgeProcessEpoch                     string
	EdgeCarrierServerSPKISHA256          string
	EdgeCarrierServerCertificateChainPEM string
	MachineIdentityPublicKey             string
	MachineIdentityThumbprint            string
}

func validEdgeCarrierServerSPKISHA256(value string) bool {
	if len(value) != len("sha256:")+sha256.Size*2 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	decoded, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil && len(decoded) == sha256.Size
}

func validEdgeCarrierServerCertificateChainPEM(value, pin string) bool {
	if len(value) == 0 || len(value) > 64<<10 || !validEdgeCarrierServerSPKISHA256(pin) {
		return false
	}
	rest := []byte(value)
	count := 0
	for len(bytes.TrimSpace(rest)) != 0 {
		block, remaining := pem.Decode(rest)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || len(block.Bytes) == 0 {
			return false
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return false
		}
		if count == 0 {
			digest := sha256.Sum256(certificate.RawSubjectPublicKeyInfo)
			if pin != "sha256:"+hex.EncodeToString(digest[:]) {
				return false
			}
		}
		count++
		if count > 8 {
			return false
		}
		rest = remaining
	}
	return count > 0
}

// CarrierAdmission is the write-only safe projection used to acquire an
// authenticated carrier. It contains identity, route, generation, and
// endpoint metadata only.
type CarrierAdmission struct {
	Binding       Binding
	AccessMode    string
	EdgeEndpoints []string
	ExpiresAt     time.Time
}
