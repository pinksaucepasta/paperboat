package peeridentity

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
	"testing"
	"time"
)

type recordingRepository struct {
	operation string
	userID    string
	value     wire.Certificate
	err       error
	root      AccountRoot
}

func (r *recordingRepository) Bootstrap(_ context.Context, operation, userID, _ string, root ed25519.PublicKey, value wire.Certificate, _ time.Time) (wire.Certificate, error) {
	r.operation, r.userID, r.value = operation, userID, value
	fingerprint := sha256.Sum256(root)
	r.root = AccountRoot{Keys: []AccountKey{{KeyID: keyIDForFingerprint(fingerprint), PublicKey: append(ed25519.PublicKey(nil), root...), Fingerprint: fingerprint, Generation: 1}}}
	return value, r.err
}

func (r *recordingRepository) Get(context.Context, string, string, uint64, time.Time) (wire.Certificate, error) {
	return r.value, r.err
}

func (r *recordingRepository) RegisterMachine(_ context.Context, request MachineRegistrationRequest, value wire.Certificate) (wire.Certificate, error) {
	r.operation, r.userID, r.value = request.OperationID, request.UserID, value
	return value, r.err
}

func TestMachineEnrollmentUsesMachineKeyAndAuthenticatedIdentity(t *testing.T) {
	repository := &recordingRepository{}
	service, err := NewService(repository)
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	raw := signedFixture(t, private, "user_123e4567-e89b-42d3-a456-426614174000", wire.RoleMachine, "machine_2eed839c-08e1-41c4-870b-2f96a5631f37", 3, 1, now.Add(-time.Minute), now.Add(time.Hour))
	quicOffset := 5 + 2 + len("user_123e4567-e89b-42d3-a456-426614174000") + 1 + 2 + len("machine_2eed839c-08e1-41c4-870b-2f96a5631f37")
	copy(raw[quicOffset:quicOffset+32], public)
	payload := raw[:len(raw)-ed25519.SignatureSize]
	copy(raw[len(payload):], ed25519.Sign(private, payload))
	request := MachineRegistrationRequest{OperationID: "operation_machine_01", UserID: "user_123e4567-e89b-42d3-a456-426614174000", MachineID: "machine_2eed839c-08e1-41c4-870b-2f96a5631f37", Generation: 3, Certificate: raw, Now: now}
	result, err := service.RegisterMachine(context.Background(), request)
	if err != nil || repository.operation != request.OperationID || result.KeyID != keyIDForFingerprint(sha256.Sum256(public)) {
		t.Fatalf("registered=%+v err=%v", result, err)
	}
	request.MachineID = "other_machine"
	if _, err := service.RegisterMachine(context.Background(), request); !errors.Is(err, wire.ErrIdentity) {
		t.Fatalf("cross-machine registration accepted: %v", err)
	}
	request.MachineID = "machine_2eed839c-08e1-41c4-870b-2f96a5631f37"
	request.Certificate = append([]byte(nil), raw...)
	request.Certificate[len(request.Certificate)-1] ^= 1
	if _, err := service.RegisterMachine(context.Background(), request); !errors.Is(err, wire.ErrSignature) {
		t.Fatalf("invalid machine signature accepted: %v", err)
	}
}

func TestServiceBootstrapsOnlySessionBoundCLIIdentity(t *testing.T) {
	repository := &recordingRepository{}
	service, _ := NewService(repository)
	rootPublic, rootPrivate, _ := ed25519.GenerateKey(nil)
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	raw := signedFixture(t, rootPrivate, "account_01", wire.RoleCLI, "cli_session_01", 1, 1, now, now.Add(time.Hour))
	fingerprint := sha256.Sum256(raw)
	rootFingerprint := sha256.Sum256(rootPublic)
	keyID := keyIDForFingerprint(rootFingerprint)
	value, err := service.Bootstrap(context.Background(), BootstrapRequest{RegisterRequest: RegisterRequest{OperationID: "operation_bootstrap_01", UserID: "account_01", KeyID: keyID, Certificate: raw, Expected: wire.Expected{AccountID: "account_01", Role: wire.RoleCLI, EndpointID: "cli_session_01", Generation: 1, Serial: 1}, ExpectedRootFingerprint: rootFingerprint, ExpectedCertificateFingerprint: fingerprint, ExpectedIssuedAt: now, ExpectedExpiresAt: now.Add(time.Hour), Now: now}, CLIClientSessionID: "cli_session_01", RootPublicKey: rootPublic})
	if err != nil || value.EndpointID != "cli_session_01" || repository.root.Keys[0].Fingerprint != rootFingerprint {
		t.Fatalf("value=%+v repository=%+v err=%v", value, repository, err)
	}
	request := BootstrapRequest{RegisterRequest: RegisterRequest{OperationID: "operation_bootstrap_02", UserID: "account_01", KeyID: keyID, Certificate: raw, Expected: wire.Expected{AccountID: "account_01", Role: wire.RoleCLI, EndpointID: "other_cli", Generation: 1, Serial: 1}, ExpectedRootFingerprint: rootFingerprint, ExpectedCertificateFingerprint: fingerprint, ExpectedIssuedAt: now, ExpectedExpiresAt: now.Add(time.Hour), Now: now}, CLIClientSessionID: "cli_session_01", RootPublicKey: rootPublic}
	if _, err := service.Bootstrap(context.Background(), request); !errors.Is(err, wire.ErrInvalid) {
		t.Fatalf("session substitution error=%v", err)
	}
	// A certificate its key did not sign never reaches the store.
	repository.operation = ""
	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-1] ^= 1
	request.Expected.EndpointID, request.Certificate, request.ExpectedCertificateFingerprint = "cli_session_01", tampered, sha256.Sum256(tampered)
	if _, err := service.Bootstrap(context.Background(), request); !errors.Is(err, wire.ErrSignature) || repository.operation != "" {
		t.Fatalf("tampered certificate error=%v stored=%q", err, repository.operation)
	}
	var typedNil *recordingRepository
	if _, err := NewService(typedNil); !errors.Is(err, wire.ErrInvalid) {
		t.Fatalf("typed nil error=%v", err)
	}
}
