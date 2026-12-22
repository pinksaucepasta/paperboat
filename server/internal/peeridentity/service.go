package peeridentity

import (
	"context"
	"crypto/ed25519"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"

	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"time"
)

// AuthorityError is a refusal from the endpoint certificate authority, named so a support report shows its source.
type AuthorityError string

func (e AuthorityError) Error() string { return string(e) }

const (
	ErrConflict    AuthorityError = "endpoint certificate registration conflicts with current authority"
	ErrUnavailable AuthorityError = "endpoint certificate authority is unavailable"
)

type RegisterRequest struct {
	OperationID                    string
	UserID                         string
	KeyID                          string
	Certificate                    []byte
	Expected                       wire.Expected
	ExpectedRootFingerprint        [sha256.Size]byte
	ExpectedCertificateFingerprint [sha256.Size]byte
	ExpectedIssuedAt               time.Time
	ExpectedExpiresAt              time.Time
	Now                            time.Time
}

type BootstrapRequest struct {
	RegisterRequest
	CLIClientSessionID string
	RootPublicKey      ed25519.PublicKey
}

type AccountRoot struct {
	Keys []AccountKey
}

type AccountKey struct {
	KeyID       string
	PublicKey   ed25519.PublicKey
	Fingerprint [sha256.Size]byte
	Generation  uint64
}

// MachineRegistrationRequest binds an endpoint certificate to the machine
// identity already authenticated by the control-plane request proof.
type MachineRegistrationRequest struct {
	OperationID string
	UserID      string
	MachineID   string
	Generation  uint64
	Certificate []byte
	Now         time.Time
}

func (s *Service) RegisterMachine(ctx context.Context, request MachineRegistrationRequest) (wire.Certificate, error) {
	if s == nil || ctx == nil || len(request.OperationID) < 8 || len(request.OperationID) > 128 ||
		!wire.ValidIdentifier(request.UserID) || !wire.ValidIdentifier(request.MachineID) ||
		request.Generation == 0 || request.Generation > wire.MaximumInteger || request.Now.IsZero() {
		return wire.Certificate{}, wire.ErrInvalid
	}
	parsed, err := wire.Parse(request.Certificate)
	if err != nil {
		return wire.Certificate{}, err
	}
	if parsed.Role != wire.RoleMachine || parsed.AccountID != request.UserID || parsed.EndpointID != request.MachineID ||
		parsed.Generation != request.Generation || parsed.Serial == 0 || parsed.Serial > wire.MaximumInteger ||
		!wire.EnrollmentWindowAccepts(parsed.IssuedAt, parsed.ExpiresAt, request.Now) {
		return wire.Certificate{}, wire.ErrIdentity
	}
	// The machine's existing, locally held QUIC key signs its own endpoint
	// claim. Its separate machine-control proof authorizes registration.
	public := ed25519.PublicKey(parsed.QUICPublicKey[:])
	certificate, err := wire.Verify(request.Certificate, public, wire.Expected{
		AccountID: request.UserID, Role: wire.RoleMachine, EndpointID: request.MachineID,
		Generation: request.Generation, Serial: parsed.Serial,
	}, request.Now)
	if err != nil {
		return wire.Certificate{}, err
	}
	certificate.RootFingerprint = sha256.Sum256(public)
	certificate.KeyID = keyIDForFingerprint(certificate.RootFingerprint)
	repository, ok := s.repository.(interface {
		RegisterMachine(context.Context, MachineRegistrationRequest, wire.Certificate) (wire.Certificate, error)
	})
	if !ok {
		return wire.Certificate{}, ErrUnavailable
	}
	return repository.RegisterMachine(ctx, request, certificate)
}

func (s *Service) TransportKeys(ctx context.Context, userID string, now time.Time) (AccountRoot, error) {
	if s == nil || ctx == nil || !wire.ValidIdentifier(userID) || now.IsZero() {
		return AccountRoot{}, wire.ErrInvalid
	}
	repository, ok := s.repository.(interface {
		ResolveTransportKeys(context.Context, string, time.Time) (AccountRoot, error)
	})
	if !ok {
		return AccountRoot{}, ErrUnavailable
	}
	return repository.ResolveTransportKeys(ctx, userID, now.UTC())
}

func (s *Service) MachineTransportSigner(ctx context.Context, userID, machineID string, now time.Time) (AccountKey, error) {
	if s == nil || ctx == nil || !wire.ValidIdentifier(userID) || !wire.ValidIdentifier(machineID) || now.IsZero() {
		return AccountKey{}, wire.ErrInvalid
	}
	repository, ok := s.repository.(interface {
		MachineTransportSigner(context.Context, string, string, time.Time) (AccountKey, error)
	})
	if !ok {
		return AccountKey{}, ErrUnavailable
	}
	return repository.MachineTransportSigner(ctx, userID, machineID, now.UTC())
}

type Repository interface {
	Bootstrap(context.Context, string, string, string, ed25519.PublicKey, wire.Certificate, time.Time) (wire.Certificate, error)
	Get(context.Context, string, string, uint64, time.Time) (wire.Certificate, error)
}

func (s *Service) Bootstrap(ctx context.Context, request BootstrapRequest) (wire.Certificate, error) {
	if s == nil || ctx == nil || !wire.ValidIdentifier(request.CLIClientSessionID) || request.Expected.Role != wire.RoleCLI || request.Expected.EndpointID != request.CLIClientSessionID || len(request.RootPublicKey) != ed25519.PublicKeySize {
		return wire.Certificate{}, wire.ErrInvalid
	}
	rootFingerprint := sha256.Sum256(request.RootPublicKey)
	if request.ExpectedRootFingerprint != rootFingerprint || request.KeyID != keyIDForFingerprint(rootFingerprint) {
		return wire.Certificate{}, wire.ErrIdentity
	}
	certificate, err := validateRegistration(request.RegisterRequest, request.RootPublicKey)
	if err != nil {
		return wire.Certificate{}, err
	}
	certificate.KeyID = keyIDForFingerprint(rootFingerprint)
	certificate.RootFingerprint = rootFingerprint
	return s.repository.Bootstrap(ctx, request.OperationID, request.UserID, request.CLIClientSessionID, append(ed25519.PublicKey(nil), request.RootPublicKey...), certificate, request.Now)
}

func (s *Service) Get(ctx context.Context, userID, endpointID string, generation uint64, now time.Time) (wire.Certificate, error) {
	if s == nil || ctx == nil || !wire.ValidIdentifier(userID) || !wire.ValidIdentifier(endpointID) || generation == 0 || generation > wire.MaximumInteger || now.IsZero() {
		return wire.Certificate{}, wire.ErrInvalid
	}
	return s.repository.Get(ctx, userID, endpointID, generation, now.UTC())
}

type Service struct{ repository Repository }

func NewService(repository Repository) (*Service, error) {
	if nilRepository(repository) {
		return nil, wire.ErrInvalid
	}
	return &Service{repository: repository}, nil
}

func validateRegistration(request RegisterRequest, rootPublic ed25519.PublicKey) (wire.Certificate, error) {
	if len(request.OperationID) < 16 || len(request.OperationID) > 256 || !wire.ValidIdentifier(request.UserID) || !wire.ValidIdentifier(request.KeyID) || request.Expected.AccountID != request.UserID || request.Expected.EndpointID == "" || request.Expected.Role.String() == "" || request.Expected.Generation == 0 || request.Now.IsZero() {
		return wire.Certificate{}, wire.ErrInvalid
	}
	certificate, err := wire.Verify(request.Certificate, rootPublic, request.Expected, request.Now)
	if err != nil {
		return wire.Certificate{}, err
	}
	if request.ExpectedCertificateFingerprint != certificate.Fingerprint || !request.ExpectedIssuedAt.Equal(certificate.IssuedAt) || !request.ExpectedExpiresAt.Equal(certificate.ExpiresAt) {
		return wire.Certificate{}, wire.ErrIdentity
	}
	return certificate, nil
}

func nilRepository(repository Repository) bool {
	if repository == nil {
		return true
	}
	value := reflect.ValueOf(repository)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

func keyIDForFingerprint(fingerprint [sha256.Size]byte) string {
	return "aek_" + hex.EncodeToString(fingerprint[:])
}

// KeyID deterministically names the trusted E2EE key represented by publicKey.
// It is intentionally derived from the public material so enrollment requests
// cannot smuggle an unrelated key identifier into a certificate document.
func KeyID(publicKey ed25519.PublicKey) (string, error) {
	if len(publicKey) != ed25519.PublicKeySize {
		return "", wire.ErrInvalid
	}
	return keyIDForFingerprint(sha256.Sum256(publicKey)), nil
}

// FingerprintForKeyID validates and decodes the canonical identifier for a
// trusted E2EE public key. The identifier is content-addressed, so callers
// can resolve the key by ID without accepting a second, unauthenticated
// fingerprint field from the wire.
func FingerprintForKeyID(keyID string) ([sha256.Size]byte, error) {
	var fingerprint [sha256.Size]byte
	if len(keyID) != len("aek_")+sha256.Size*2 || !wire.ValidIdentifier(keyID) || !strings.HasPrefix(keyID, "aek_") {
		return fingerprint, wire.ErrInvalid
	}
	decoded, err := hex.DecodeString(keyID[len("aek_"):])
	if err != nil || len(decoded) != len(fingerprint) {
		return fingerprint, wire.ErrInvalid
	}
	copy(fingerprint[:], decoded)
	if keyIDForFingerprint(fingerprint) != keyID {
		return [sha256.Size]byte{}, wire.ErrInvalid
	}
	return fingerprint, nil
}
