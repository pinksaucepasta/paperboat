package identitybootstrap

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/endpointidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
)

type bootstrapClientFunc func(context.Context, string, api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error)

func (f bootstrapClientFunc) BootstrapE2EEFresh(ctx context.Context, operation string, input api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error) {
	return f(ctx, operation, input)
}

func TestEnrollCLIExistingAccountCreatesIndependentMachineIdentity(t *testing.T) {
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	rootPublic, _, _ := ed25519.GenerateKey(nil)
	rootDir := shorttemp.Dir(t)
	store := config.ProfileStore{Path: rootDir, Secrets: config.FileSecretStore{Dir: filepath.Join(rootDir, "secrets")}}
	var enrolledPublic []byte
	client := bootstrapClientFunc(func(_ context.Context, _ string, input api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error) {
		enrolledPublic, _ = base64.RawURLEncoding.Strict().DecodeString(input.RootPublicKey)
		return bootstrapResult(input), nil
	})
	request := CLIRequest{Store: store, Client: client, Issuer: "https://api.example.test", AccountID: "account_1", CLIClientSessionID: "cli_1", Now: func() time.Time { return now }}
	first, err := EnrollCLI(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := EnrollCLI(context.Background(), request)
	if err != nil || second.RootFingerprint != first.RootFingerprint || second.CertificateFingerprint != first.CertificateFingerprint {
		t.Fatalf("second enrollment failed: result=%+v err=%v", second, err)
	}
	storedRoot, err := store.LoadPeerMachineSigningPublic(request.Issuer, request.AccountID)
	if err != nil || !bytes.Equal(storedRoot, enrolledPublic) || bytes.Equal(enrolledPublic, rootPublic) {
		t.Fatalf("stored root=%x err=%v", storedRoot, err)
	}
	clear(storedRoot)
	if _, err := store.LoadPeerCertificate(request.Issuer, request.CLIClientSessionID); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollCLINewRootCreatesPersistsAndExactlyReplaysIdentity(t *testing.T) {
	now := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	root := shorttemp.Dir(t)
	store := config.ProfileStore{Path: root, Secrets: config.FileSecretStore{Dir: filepath.Join(root, "secrets")}}
	var firstOperation string
	var firstInput api.E2EEBootstrapInput
	client := bootstrapClientFunc(func(_ context.Context, operation string, input api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error) {
		if firstOperation == "" {
			firstOperation, firstInput = operation, input
		} else if operation != firstOperation || input != firstInput {
			t.Fatalf("bootstrap replay changed: %q %+v", operation, input)
		}
		rootPublic, err := base64.RawURLEncoding.DecodeString(input.RootPublicKey)
		if err != nil || len(rootPublic) != ed25519.PublicKeySize {
			t.Fatal("invalid root public key")
		}
		raw, _ := base64.RawURLEncoding.DecodeString(input.Certificate.Certificate)
		certificate, err := endpointidentity.Verify(raw, ed25519.PublicKey(rootPublic), endpointidentity.Expected{AccountID: "account_1", Role: endpointidentity.RoleCLI, EndpointID: "cli_1", Generation: 1}, now)
		if err != nil || certificate.Claims.Serial != 1 {
			t.Fatalf("certificate=%+v err=%v", certificate, err)
		}
		return bootstrapResult(input), nil
	})
	request := CLIRequest{Store: store, Client: client, Issuer: "https://api.example.test", AccountID: "account_1", CLIClientSessionID: "cli_1", Now: func() time.Time { return now }}
	first, err := EnrollCLI(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := EnrollCLI(context.Background(), request)
	if err != nil || second.RootFingerprint != first.RootFingerprint || second.CertificateFingerprint != first.CertificateFingerprint {
		t.Fatalf("second enrollment did not replay: result=%+v err=%v", second, err)
	}
}

func TestFreshBootstrapPersistsIdentityBeforeReturning(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	root := shorttemp.Dir(t)
	store := config.ProfileStore{Path: root, Secrets: config.FileSecretStore{Dir: filepath.Join(root, "secrets")}}
	client := bootstrapClientFunc(func(_ context.Context, _ string, input api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error) {
		return bootstrapResult(input), nil
	})
	request := CLIRequest{Store: store, Client: client, Issuer: "https://api.example.test", AccountID: "account_1", CLIClientSessionID: "cli_fresh", Now: func() time.Time { return now }}
	result, err := EnrollCLI(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	rootPublic, err := store.LoadPeerMachineSigningPublic(request.Issuer, request.AccountID)
	if err != nil || len(rootPublic) != ed25519.PublicKeySize {
		t.Fatalf("stored root err=%v", err)
	}
	stored, err := store.LoadPeerCertificate(request.Issuer, request.CLIClientSessionID)
	if err != nil {
		t.Fatalf("stored certificate: %v", err)
	}
	if got := sha256.Sum256(stored.Raw); hex.EncodeToString(got[:]) != result.CertificateFingerprint {
		t.Fatalf("stored certificate fingerprint=%x want=%s", got, result.CertificateFingerprint)
	}
}

func TestFreshBootstrapUsesEndpointScopedSigningKeyAndExactlyReplays(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	root := shorttemp.Dir(t)
	store := config.ProfileStore{Path: root, Secrets: config.FileSecretStore{Dir: filepath.Join(root, "secrets")}}
	old, err := store.FreshPeerIdentityKeys("https://api.example.test", "account_1", "cli_old")
	if err != nil {
		t.Fatal(err)
	}
	oldPublic := append(ed25519.PublicKey(nil), old.RootPrivate.Public().(ed25519.PublicKey)...)
	clearKeys(&old)

	var firstOperation, firstPublic string
	client := bootstrapClientFunc(func(_ context.Context, operation string, input api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error) {
		if firstOperation == "" {
			firstOperation, firstPublic = operation, input.RootPublicKey
		} else if operation != firstOperation || input.RootPublicKey != firstPublic {
			t.Fatal("fresh enrollment retry changed its durable endpoint identity")
		}
		return bootstrapResult(input), nil
	})
	request := CLIRequest{Store: store, Client: client, Issuer: "https://api.example.test", AccountID: "account_1", CLIClientSessionID: "cli_fresh", Now: func() time.Time { return now }}
	first, err := EnrollCLI(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := EnrollCLI(context.Background(), request)
	if err != nil || second.RootFingerprint != first.RootFingerprint || second.CertificateFingerprint != first.CertificateFingerprint {
		t.Fatalf("fresh replay result=%+v want=%+v err=%v", second, first, err)
	}
	freshPublic, err := base64.RawURLEncoding.Strict().DecodeString(firstPublic)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(freshPublic)
	defer clear(oldPublic)
	if bytes.Equal(freshPublic, oldPublic) {
		t.Fatal("fresh enrollment reused another session's signing identity")
	}
}

func TestFreshCLICertificateRenewsWithoutAnotherMachine(t *testing.T) {
	now := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	root := shorttemp.Dir(t)
	store := config.ProfileStore{Path: root, Secrets: config.FileSecretStore{Dir: filepath.Join(root, "secrets")}}
	var signer string
	var serials []uint64
	client := bootstrapClientFunc(func(_ context.Context, _ string, input api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error) {
		if signer == "" {
			signer = input.RootPublicKey
		} else if signer != input.RootPublicKey {
			t.Fatal("renewal changed the machine signing key")
		}
		raw, err := base64.RawURLEncoding.DecodeString(input.Certificate.Certificate)
		if err != nil {
			t.Fatal(err)
		}
		certificate, err := endpointidentity.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		serials = append(serials, certificate.Claims.Serial)
		return bootstrapResult(input), nil
	})
	request := CLIRequest{Store: store, Client: client, Issuer: "https://api.example.test", AccountID: "account_1", CLIClientSessionID: "cli_fresh", Now: func() time.Time { return now }}
	first, err := EnrollCLI(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(84 * 24 * time.Hour)
	renewed, err := EnrollCLI(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Certificate.Claims.Serial != 2 || renewed.CertificateFingerprint == first.CertificateFingerprint || !slices.Equal(serials, []uint64{1, 2}) {
		t.Fatalf("renewal serials=%v first=%d renewed=%d", serials, first.Certificate.Claims.Serial, renewed.Certificate.Claims.Serial)
	}
}

func TestFreshBootstrapBackdatesCertificateForBoundedWindowsClockSkew(t *testing.T) {
	clientNow := time.Date(2026, 9, 3, 12, 0, 16, 0, time.UTC)
	serverNow := clientNow.Add(-16 * time.Second)
	root := shorttemp.Dir(t)
	store := config.ProfileStore{Path: root, Secrets: config.FileSecretStore{Dir: filepath.Join(root, "secrets")}}
	client := bootstrapClientFunc(func(_ context.Context, _ string, input api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error) {
		public, err := base64.RawURLEncoding.Strict().DecodeString(input.RootPublicKey)
		if err != nil {
			return api.E2EEBootstrapResult{}, err
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Certificate.Certificate)
		if err != nil {
			return api.E2EEBootstrapResult{}, err
		}
		certificate, err := endpointidentity.Verify(raw, ed25519.PublicKey(public), endpointidentity.Expected{AccountID: "account_1", Role: endpointidentity.RoleCLI, EndpointID: "cli_fresh", Generation: 1}, serverNow)
		if err != nil {
			return api.E2EEBootstrapResult{}, err
		}
		if !certificate.Claims.IssuedAt.Equal(clientNow.Add(-CertificateClockSkew)) || !certificate.Claims.ExpiresAt.Equal(clientNow.Add(CertificateLifetime)) {
			t.Fatalf("certificate times=%s..%s", certificate.Claims.IssuedAt, certificate.Claims.ExpiresAt)
		}
		return bootstrapResult(input), nil
	})
	_, err := EnrollCLI(context.Background(), CLIRequest{Store: store, Client: client, Issuer: "https://api.example.test", AccountID: "account_1", CLIClientSessionID: "cli_fresh", Now: func() time.Time { return clientNow }})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBootstrapRejectsServerSubstitution(t *testing.T) {
	root := shorttemp.Dir(t)
	store := config.ProfileStore{Path: root, Secrets: config.FileSecretStore{Dir: filepath.Join(root, "secrets")}}
	client := bootstrapClientFunc(func(_ context.Context, _ string, input api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error) {
		input.Certificate.EndpointID = "other_cli"
		return bootstrapResult(input), nil
	})
	_, err := EnrollCLI(context.Background(), CLIRequest{Store: store, Client: client, Issuer: "https://api.example.test", AccountID: "account_1", CLIClientSessionID: "cli_1", Now: func() time.Time { return time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC) }})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err=%v", err)
	}
}

func rootKeyID(public ed25519.PublicKey) string {
	fingerprint := sha256.Sum256(public)
	return "aek_" + hex.EncodeToString(fingerprint[:])
}

func bootstrapResult(input api.E2EEBootstrapInput) api.E2EEBootstrapResult {
	public, _ := base64.RawURLEncoding.DecodeString(input.RootPublicKey)
	fingerprint := sha256.Sum256(public)
	keyID := rootKeyID(ed25519.PublicKey(public))
	return api.E2EEBootstrapResult{KeyID: keyID, TrustedKeys: []api.E2EEKey{{KeyID: keyID, PublicKey: input.RootPublicKey, Fingerprint: hex.EncodeToString(fingerprint[:]), Generation: 1}}, Certificate: input.Certificate}
}

func TestSameEndpointCertificateDocumentIgnoresCompatibilityOnlyRootFingerprint(t *testing.T) {
	want := api.EndpointCertificateDocument{Version: 1, AccountID: "account_1", KeyID: "aek_key", EndpointID: "cli_1", Role: "cli", Generation: 1, Serial: 1, IssuedAt: "2026-08-03T00:00:00Z", ExpiresAt: "2026-09-02T00:00:00Z", Certificate: "certificate", CertificateFingerprint: strings.Repeat("a", 64), RootFingerprint: strings.Repeat("b", 64)}
	got := want
	got.RootFingerprint = ""
	if !sameEndpointCertificateDocument(got, want) {
		t.Fatal("compatibility-only root fingerprint changed canonical document equality")
	}
	got.Serial++
	if sameEndpointCertificateDocument(got, want) {
		t.Fatal("canonical certificate field mismatch was accepted")
	}
}

// The client's certificate times are the shared owner's (the server's acceptance check uses the same numbers).
func TestCertificateTimesComeFromTheSharedOwner(t *testing.T) {
	if CertificateLifetime != wire.CertificateLifetime || CertificateClockSkew != wire.ClockSkewAllowance {
		t.Fatalf("client times drifted from shared/peeridentity: %v %v", CertificateLifetime, CertificateClockSkew)
	}
}
