// Package selfhost owns account/team/global-scoped installation authority.
package selfhost

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

var (
	ErrInvalid       = errors.New("invalid self-hosted server request")
	ErrUnauthorized  = errors.New("self-hosted server authority rejected")
	ErrExpired       = errors.New("installation code expired; run pbh selfhost code again")
	ErrUsed          = errors.New("installation already belongs to another scope")
	ErrRevoked       = errors.New("installation removed; reinstall before enrollment")
	ErrLimit         = errors.New("self-hosted server limit reached")
	ErrUnreachable   = errors.New("server could not be verified at this address; check address, port and enrollment code")
	ErrNodeName      = fmt.Errorf("%w: install a Paperboat node with the command from the admin panel; its endpoint host must be <region>-<label> in the node domain", ErrInvalid)
	ErrNodeNameTaken = fmt.Errorf("%w: a workspace's own server already has this name; pick another label", ErrUsed)
	ErrNodeReplaced  = fmt.Errorf("%w: another enrolment installed a node under this name meanwhile; enrol again", ErrUsed)
	ErrNodeAddress   = fmt.Errorf("%w: enter the node's public IP address as the claim address", ErrInvalid)
)

type Service struct {
	ingressMu               sync.Mutex
	ingressCursor           string
	ingressObservationMu    sync.Mutex
	ingressFailureClass     string
	ingressFailureReference string
	database                *db.DB
	key                     string
	now                     func() time.Time
	// allowPrivateIngress lets claim and ingress verification accept private (RFC 1918 / ULA) addresses,
	// for a staging stack on a LAN. Production configuration refuses it (config.Selfhost).
	allowPrivateIngress bool
	ControlURL          string
	TrustDocuments      func(context.Context) ([]byte, []byte, error)
	Names               *NodeNames // nil: no DNS publisher, nodes keep the host they report
	DialAddress         func(context.Context, string) (string, error)
	// ProbeIngress replaces VerifyIngress inside ReconcileIngress when set (tests hold probes open).
	ProbeIngress func(context.Context, string) error
	// probeAddress replaces the outside check of one address inside RecheckIngress when set (tests).
	probeAddress  func(ip netip.Addr, node string) bool
	ingressChecks map[string]ingressCheck // by installation, of the worker that runs RecheckIngress
	// PortProbeDial replaces the port probe's dialer when set (tests).
	PortProbeDial func(ctx context.Context, network, address string) (net.Conn, error)
}

func New(database *db.DB, encryptionKey string) *Service {
	return &Service{database: database, key: encryptionKey, now: time.Now}
}

// AllowPrivateIngress accepts private node addresses for claim and ingress verification. Addresses are
// still resolved once and pinned, and every node still proves its credential.
func (s *Service) AllowPrivateIngress() { s.allowPrivateIngress = true }

// ingressIP reports whether anybody's node may be reached at ip: a public address, or a private one when allowed.
func (s *Service) ingressIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return publicIngressIP(ip) || s.allowPrivateIngress && privateIP(ip)
}

// privateIP reports whether ip is in a private network; a cloud's metadata address never is, though some lie in fd00::/8.
func privateIP(ip netip.Addr) bool {
	_, refused := lanaddr.Blocked(ip)
	return !refused && ip.Unmap().IsPrivate()
}

// ingressFor is ingressIP for a node of this kind of scope. A machine an admin adds for everybody (global) may stand in the
// private network of the server; anybody else could use such an address to look around in there.
func (s *Service) ingressFor(kind string) func(netip.Addr) bool {
	return func(ip netip.Addr) bool { return s.ingressIP(ip) || kind == "global" && privateIP(ip) }
}

func (s *Service) available() bool {
	return s != nil && s.database != nil && s.database.SQL() != nil && len(s.key) >= 32
}
func randomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func randomIdentity() string { return uuid.NewString() }
func validRegion(v string) bool {
	if len(v) == 0 || len(v) > 63 || v[0] < 'a' || v[0] > 'z' {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
func digest(v string) []byte { h := sha256.Sum256([]byte(v)); return h[:] }
func publicKey(v string) (ed25519.PublicKey, error) {
	b, e := base64url.Decode(v)
	if e != nil || len(b) != ed25519.PublicKeySize {
		return nil, ErrInvalid
	}
	return ed25519.PublicKey(b), nil
}

func validLabel(v string, max int) bool {
	return len(v) > 0 && len(v) <= max && strings.TrimSpace(v) == v && strings.IndexFunc(v, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) < 0
}
func validHost(v string, allowed func(netip.Addr) bool) bool {
	if !validLabel(v, 253) {
		return false
	}
	if ip, e := netip.ParseAddr(v); e == nil {
		return allowed(ip)
	}
	if strings.ContainsAny(v, " /:@?#\\") {
		return false
	}
	for _, part := range strings.Split(v, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return strings.Contains(v, ".")
}
func (s *Service) RuntimeNode(ctx context.Context, credential string) (string, error) {
	if !s.available() {
		return "", ErrUnauthorized
	}
	if len(credential) < 32 {
		return "", nodeauth.ErrNotFound
	}
	var id string
	e := s.database.SQL().QueryRowContext(ctx, `SELECT i.node_id FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE i.runtime_hash=$1 AND i.state='active' AND i.claim_complete AND (i.expires_at IS NULL OR i.expires_at>now()) AND n.state<>'retired'`, digest(credential)).Scan(&id)
	if e == sql.ErrNoRows {
		e = nodeauth.ErrNotFound
	}
	return id, e
}
func (s *Service) RuntimeCredential(ctx context.Context, nodeID string) (string, error) {
	if !s.available() {
		return "", ErrUnauthorized
	}
	var encrypted []byte
	e := s.database.SQL().QueryRowContext(ctx, `SELECT i.runtime_ciphertext FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE i.node_id=$1 AND i.state='active' AND i.claim_complete AND (i.expires_at IS NULL OR i.expires_at>now()) AND n.state<>'retired'`, nodeID).Scan(&encrypted)
	if e == sql.ErrNoRows {
		return "", nodeauth.ErrNotFound
	}
	if e != nil {
		return "", e
	}
	return secrets.Decrypt(s.key, encrypted)
}
func (s *Service) IsSelfHosted(ctx context.Context, nodeID string) (bool, error) {
	var yes bool
	if !s.available() {
		return false, ErrUnauthorized
	}
	e := s.database.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.selfhost_installations WHERE node_id=$1)`, nodeID).Scan(&yes)
	return yes, e
}
