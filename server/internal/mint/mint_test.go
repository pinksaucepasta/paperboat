package mint

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"

	"github.com/pinksaucepasta/paperboat/shared/base64url/base64urltest"
	"github.com/pinksaucepasta/paperboat/shared/jwks"
	"github.com/pinksaucepasta/paperboat/shared/relaylimits"
)

func testKey(seedByte byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed([]byte(strings.Repeat(string([]byte{seedByte}), ed25519.SeedSize)))
}

func TestSignPublishesFrozenClaims(t *testing.T) {
	provider, err := New([]Key{{ID: "key-2", PrivateKey: testKey(2)}, {ID: "key-1", PrivateKey: testKey(1)}}, "key-2", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	issuedAt := time.Unix(1_700_000_000, 0)
	token, err := provider.Sign(ProofInput{Issuer: "https://api.example.test", EnvironmentID: "env_1", UserID: "usr_1", CLIClientSessionID: "cls_1", JTI: "jti_1", Nonce: "nonce_1", IssuedAt: issuedAt, ExpiresAt: issuedAt.Add(2 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("parts = %d", len(parts))
	}
	var header map[string]any
	var payload map[string]any
	decodeJSONPart(t, parts[0], &header)
	decodeJSONPart(t, parts[1], &payload)
	if header["alg"] != "EdDSA" || header["typ"] != ProofType || header["kid"] != "key-2" {
		t.Fatalf("header = %#v", header)
	}
	if payload["aud"] != "t3-env:env_1" || payload["sub"] != "usr_1" || payload["clientSessionId"] != "cls_1" {
		t.Fatalf("payload = %#v", payload)
	}
	if _, ok := payload["cnf"]; ok {
		t.Fatal("unexpected cnf claim")
	}
	if !ed25519.Verify(testKey(2).Public().(ed25519.PublicKey), []byte(parts[0]+"."+parts[1]), mustDecode(t, parts[2])) {
		t.Fatal("invalid signature")
	}
}

// testRawKey is a nonzero 32-byte public key as the server encodes it.
func testRawKey(seed byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{seed}, 32))
}

func TestSignRelayGrantPublishesFrozenTypeAndRejectsLongLifetime(t *testing.T) {
	provider, err := New([]Key{{ID: "relay-key", PrivateKey: testKey(31)}}, "relay-key", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	g := peernetwork.RelayGrant{Version: 1, Issuer: "https://api.example.test", Audience: peernetwork.RelayGrantAudience, IssuedAt: 1_700_000_000, ExpiresAt: 1_700_000_060, Generation: 4, AccountID: "account_1", EndpointID: "endpoint_1", WireGuardPublicKey: testRawKey(1), CertificateFingerprint: strings.Repeat("0", 64), QUICPublicKey: testRawKey(2), NodeID: "node_1", NodeGeneration: 3, ProcessEpoch: "epoch_1"}
	token, err := provider.SignRelayGrant(g)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	var header map[string]any
	decodeJSONPart(t, parts[0], &header)
	if header["alg"] != "EdDSA" || header["typ"] != peernetwork.RelayGrantType || header["kid"] != "relay-key" {
		t.Fatalf("header = %#v", header)
	}
	long := g
	long.ExpiresAt = g.IssuedAt + int64(relaylimits.MaxGrantLifetime/time.Second) + 1
	if _, err := provider.SignRelayGrant(long); err == nil {
		t.Fatal("accepted relay grant longer than relaylimits.MaxGrantLifetime")
	}
	g.DiscoPublicKey = testRawKey(5)
	if _, err := provider.SignRelayGrant(g); err != nil {
		t.Fatalf("valid grant with a disco key: %v", err)
	}
	scope := peernetwork.Scope{ResourceKind: "machine_access", ResourceID: "access_1", ResourceGeneration: 1, Capability: "file_transfer", Direction: "dial", Port: 443, ExpiresAt: 1_700_000_005}
	withScope := func(s peernetwork.Scope) peernetwork.RelayGrant {
		out := g
		out.Memberships = []peernetwork.Scope{s}
		return out
	}
	token, err = provider.SignRelayGrant(withScope(scope))
	if err != nil {
		t.Fatalf("short live application scope rejected: %v", err)
	}
	parts = strings.Split(token, ".")
	if !ed25519.Verify(testKey(31).Public().(ed25519.PublicKey), []byte(parts[0]+"."+parts[1]), mustDecode(t, parts[2])) {
		t.Fatal("invalid relay signature")
	}
	// The signed body is the shared type exactly: relays and CLIs decode it with DecodeSigned.
	var body peernetwork.RelayGrant
	if err := peernetwork.DecodeSigned(mustDecode(t, parts[1]), &body); err != nil || body.ExpiresAt != 1_700_000_060 || body.Memberships[0].ExpiresAt != 1_700_000_005 {
		t.Fatalf("signed body = %+v, %v", body, err)
	}
	for _, expiry := range []int64{1_700_000_000, 1_699_999_999} {
		scope.ExpiresAt = expiry
		if _, err := provider.SignRelayGrant(withScope(scope)); err != nil {
			t.Fatal("expired admission scope must remain signed for live revocation", err)
		}
	}
	scope.ExpiresAt = 0
	if _, err := provider.SignRelayGrant(withScope(scope)); err == nil {
		t.Fatal("malformed scope expiry signed")
	}
	// Mint signs exactly what relays accept (peernetwork.ValidGrantScope): a recording scope, never an unknown one.
	scope.ExpiresAt, scope.ResourceKind, scope.Capability = 1_700_000_005, "recording", "recording"
	if _, err := provider.SignRelayGrant(withScope(scope)); err != nil {
		t.Fatalf("recording scope refused: %v", err)
	}
	unknown, port := scope, scope
	unknown.Capability, port.Port = "unknown", 22
	for _, bad := range []peernetwork.Scope{unknown, port} {
		if _, err := provider.SignRelayGrant(withScope(bad)); err == nil {
			t.Fatalf("a scope relays refuse was signed: %+v", bad)
		}
	}
	zero := g
	zero.WireGuardPublicKey = base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if _, err := provider.SignRelayGrant(zero); err == nil {
		t.Fatal("an all-zero endpoint key relays refuse was signed")
	}
}

func TestJWKSIncludesRotationOverlapKeys(t *testing.T) {
	provider, err := New([]Key{{ID: "current", PrivateKey: testKey(3)}, {ID: "previous", PrivateKey: testKey(4)}}, "current", 90*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	provider.ServeHTTP(recorder, httptest.NewRequest("GET", "/.well-known/jwks.json", nil))
	if got := recorder.Header().Get("Cache-Control"); got != "public, max-age=90" {
		t.Fatalf("cache-control = %q", got)
	}
	var body struct {
		Keys []map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Keys) != 2 {
		t.Fatalf("keys = %d", len(body.Keys))
	}
	ids := map[string]bool{}
	for _, key := range body.Keys {
		ids[key["kid"]] = true
		if key["kty"] != "OKP" || key["crv"] != "Ed25519" || key["alg"] != "EdDSA" || key["use"] != "sig" {
			t.Fatalf("key = %#v", key)
		}
	}
	if !ids["current"] || !ids["previous"] {
		t.Fatalf("ids = %#v", ids)
	}
}

func TestSigningKeyRollbackUsesPublishedOverlapKey(t *testing.T) {
	keys := []Key{{ID: "current", PrivateKey: testKey(7)}, {ID: "previous", PrivateKey: testKey(8)}}
	now := time.Unix(1_700_000_000, 0)
	input := ProofInput{Issuer: "issuer", EnvironmentID: "env", UserID: "user", CLIClientSessionID: "client", JTI: "jti", Nonce: "nonce", IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
	current, err := New(keys, "current", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	rolledBack, err := New(keys, "previous", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	currentToken, _ := current.Sign(input)
	rollbackToken, _ := rolledBack.Sign(input)
	var currentHeader map[string]any
	var rollbackHeader map[string]any
	decodeJSONPart(t, strings.Split(currentToken, ".")[0], &currentHeader)
	decodeJSONPart(t, strings.Split(rollbackToken, ".")[0], &rollbackHeader)
	if currentHeader["kid"] != "current" || rollbackHeader["kid"] != "previous" {
		t.Fatalf("current=%#v rollback=%#v", currentHeader, rollbackHeader)
	}
}

func TestSignRejectsOverlongProof(t *testing.T) {
	provider, _ := New([]Key{{ID: "key", PrivateKey: testKey(5)}}, "key", time.Minute)
	now := time.Now()
	_, err := provider.Sign(ProofInput{Issuer: "issuer", EnvironmentID: "env", UserID: "user", CLIClientSessionID: "client", JTI: "jti", Nonce: "nonce", IssuedAt: now, ExpiresAt: now.Add(MaxProofTTL + time.Second)})
	if err == nil {
		t.Fatal("expected lifetime error")
	}
}

func TestSignCredentialUsesExactClassBindings(t *testing.T) {
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	provider, err := New([]Key{{ID: "key-1", PrivateKey: testKey(1)}}, "key-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	token, err := provider.SignCredential(CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-enrollment", Subject: "env_1", JTI: "jti_enroll_1", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "helper_enrollment", Scopes: []string{"helper:enroll"}, EnvironmentID: "env_1", AccountID: "user_1", EnrollmentID: "enr_1"})
	if err != nil || token == "" {
		t.Fatalf("enrollment credential = %q, %v", token, err)
	}
	claims, err := provider.VerifyCredential(token, "https://api.example.test", "helper_enrollment", now)
	if err != nil || claims.EnrollmentID != "enr_1" || claims.EnvironmentID != "env_1" || claims.AccountID != "user_1" {
		t.Fatalf("verified claims = %#v, %v", claims, err)
	}
	// The elevated installer pins account_id against the managed SSH CA set's owner: it is never left out.
	if _, err := provider.SignCredential(CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-enrollment", Subject: "env_1", JTI: "jti_enroll_3", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "helper_enrollment", Scopes: []string{"helper:enroll"}, EnvironmentID: "env_1", EnrollmentID: "enr_1"}); err == nil {
		t.Fatal("enrollment credential without account_id signed")
	}
	tampered := token[:len(token)-1] + "A"
	if _, err := provider.VerifyCredential(tampered, "https://api.example.test", "helper_enrollment", now); err == nil {
		t.Fatal("tampered credential accepted")
	} else {
		var verificationError CredentialVerificationError
		if !errors.As(err, &verificationError) || verificationError.Code == "" {
			t.Fatalf("verification failure did not expose its typed code: %v", err)
		}
	}
	if _, err := provider.SignCredential(CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-enrollment", Subject: "env_1", JTI: "jti_enroll_2", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "helper_enrollment", Scopes: []string{"helper:connect"}, EnvironmentID: "env_1", AccountID: "user_1", EnrollmentID: "enr_1"}); err == nil {
		t.Fatal("broader or wrong scope accepted")
	}
}

// A credential has exactly one accepted spelling: a lenient decoder read a flipped unused trailing bit of the
// signature, or a CR/LF anywhere in it, as the same bytes, so one token had many valid spellings.
func TestVerifyCredentialRefusesNonCanonicalSignatureSpellings(t *testing.T) {
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	provider, err := New([]Key{{ID: "key-1", PrivateKey: testKey(1)}}, "key-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	token, err := provider.SignCredential(CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-enrollment", Subject: "env_1", JTI: "jti_enroll_1", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "helper_enrollment", Scopes: []string{"helper:enroll"}, EnvironmentID: "env_1", EnrollmentID: "enr_1", AccountID: "user_1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.VerifyCredential(token, "https://api.example.test", "helper_enrollment", now); err != nil {
		t.Fatalf("canonical credential refused: %v", err)
	}
	cut := strings.LastIndexByte(token, '.') + 1
	variants := base64urltest.NonCanonical(token[cut:])
	if len(variants) != 2 {
		t.Fatalf("signature segment has no unused trailing bits: %d variants", len(variants))
	}
	for _, signature := range variants {
		var verificationError CredentialVerificationError
		if _, err := provider.VerifyCredential(token[:cut]+signature, "https://api.example.test", "helper_enrollment", now); !errors.As(err, &verificationError) || verificationError.Code != CredentialSignatureInvalid {
			t.Fatalf("signature spelled %q: err = %v, want %s", signature, err, CredentialSignatureInvalid)
		}
	}
}

func TestPrivateAccessCredentialUsesOnlyProtocolAudiences(t *testing.T) {
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	provider, err := New([]Key{{ID: "private-key", PrivateKey: testKey(21)}}, "private-key", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	input := CredentialInput{
		Issuer: "https://api.example.test", Audience: "paperboat-preview-http", Subject: "acct_1",
		JTI: "nonce_1", IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "private_access",
		Scopes: []string{"private:access"}, EnvironmentID: "paperboat-private-access", AccountID: "acct_1",
		UserID: "user_1", MachineID: "machine_1", SessionID: "session_1", ResourceKind: "preview",
		ResourceID: "preview_1", RouteID: "route_1", OperationID: "operation_1", Protocol: "http",
		CarrierSessionID: "carrier_session_1", RouteGeneration: 1, ProcessGeneration: 1, ConfigGeneration: 1,
		InstallationGeneration: 2, SessionGeneration: 3, AssignmentGeneration: 4, EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_001",
		Method: "GET", Host: "preview.example.test", Path: "/api", AccessMode: "private", RequestHash: strings.Repeat("a", 64),
		IdempotencyKey: "idem_1", RequestID: "req_001", CorrelationID: "corr_001",
	}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, input.CredentialClass, now)
	if err != nil || claims.Audience != input.Audience || claims.ResourceID != input.ResourceID || claims.InstallationGeneration != input.InstallationGeneration || claims.SessionGeneration != input.SessionGeneration || claims.AssignmentGeneration != input.AssignmentGeneration || claims.EdgeNodeID != input.EdgeNodeID || claims.EdgeProcessEpoch != input.EdgeProcessEpoch {
		t.Fatalf("private access claims = %#v, %v", claims, err)
	}
	for _, audience := range []string{"paperboat-edge", "paperboat-control", "paperboat-private-access", ""} {
		invalid := input
		invalid.Audience = audience
		if _, err := provider.SignCredential(invalid); err == nil {
			t.Fatalf("audience %q accepted for private access", audience)
		}
	}
}

func TestNativePrivateCredentialBindsExactLoopbackTarget(t *testing.T) {
	provider, err := NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "usr_1", JTI: "jti_native_private_1", IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "native_private", WorkspaceID: "personal", ActorAccountID: "usr_1", Scopes: []string{"private:native"}, EnvironmentID: "env_1", AccountID: "acct_1", MachineID: "machine_1", UserID: "usr_1", CLIClientSessionID: "cli_1", AssignmentID: "umas_1", OperationID: "operation_private_1", ResourceKind: "machine_service", ResourceID: "machine_1", RouteID: "tcp:22", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:22", ExpectedGeneration: 2, RouteGeneration: 3, TargetGeneration: 4, InstallationGeneration: 2, BootID: "boot-012345678901", PolicyGeneration: 3, AnnouncementGeneration: 4}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, input.CredentialClass, now)
	if err != nil || claims.ResourceID != input.ResourceID || claims.RouteID != input.RouteID || claims.TargetAddress != input.TargetAddress || claims.TargetGeneration != input.TargetGeneration || claims.AssignmentID != input.AssignmentID || claims.CLIClientSessionID != input.CLIClientSessionID {
		t.Fatalf("claims=%+v err=%v", claims, err)
	}
	for name, mutate := range map[string]func(*CredentialInput){
		"network target":    func(v *CredentialInput) { v.TargetAddress = "192.0.2.1:22" },
		"protocol":          func(v *CredentialInput) { v.Protocol = "http" },
		"target generation": func(v *CredentialInput) { v.TargetGeneration = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			changed := input
			changed.JTI += name
			mutate(&changed)
			if _, err := provider.SignCredential(changed); err == nil {
				t.Fatal("invalid binding signed")
			}
		})
	}
}

func TestSignCredentialExecOperationBindsExactOperation(t *testing.T) {
	provider, err := New([]Key{{ID: "key-1", PrivateKey: testKey(1)}}, "key-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "usr_1", JTI: "jti_exec_1", SourceMachineID: "machine_1", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "exec_operation", WorkspaceID: "personal", ActorAccountID: "usr_1", Scopes: []string{"exec:operate"}, EnvironmentID: "env_1", MachineID: "machine_1", UserID: "usr_1", CLIClientSessionID: "cli_1", OperationID: "operation_exec_1"}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, "exec_operation", now.Add(time.Minute))
	if err != nil || claims.OperationID != input.OperationID || claims.SourceMachineID != input.SourceMachineID {
		t.Fatalf("claims=%#v err=%v", claims, err)
	}
	sessionSource := input
	sessionSource.SourceMachineID = ""
	sessionToken, err := provider.SignCredential(sessionSource)
	if err != nil {
		t.Fatal(err)
	}
	sessionClaims, err := provider.VerifyCredential(sessionToken, input.Issuer, "exec_operation", now)
	if err != nil || sessionClaims.SourceMachineID != "" || sessionClaims.CLIClientSessionID != input.CLIClientSessionID {
		t.Fatal("session source binding lost")
	}
	sessionSource.CLIClientSessionID = ""
	if _, err := provider.SignCredential(sessionSource); err == nil {
		t.Fatal("missing peer endpoint accepted")
	}
	input.OperationID = ""
	if _, err := provider.SignCredential(input); err == nil {
		t.Fatal("missing operation binding accepted")
	}
	input.OperationID = "operation_exec_1"
	input.Scopes = []string{"terminal:operate"}
	if _, err := provider.SignCredential(input); err == nil {
		t.Fatal("terminal scope accepted for exec credential")
	}
}

func TestTerminalOperationRequiresOneExactRoleScope(t *testing.T) {
	provider, err := NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	base := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "usr_1", JTI: "jti_terminal_1", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "terminal_operation", WorkspaceID: "personal", ActorAccountID: "usr_1", EnvironmentID: "env_1", AccountID: "usr_1", MachineID: "machine_1", UserID: "usr_1", CLIClientSessionID: "cli_1", SessionID: "session_1", AssignmentID: "access_1", ExpectedGeneration: 7}
	for _, scope := range []string{"terminal:view", "terminal:control", "terminal:operate"} {
		input := base
		input.Scopes = []string{scope}
		input.JTI += scope
		token, signErr := provider.SignCredential(input)
		if signErr != nil {
			t.Fatalf("sign %s: %v", scope, signErr)
		}
		claims, verifyErr := provider.VerifyCredential(token, input.Issuer, "terminal_operation", now)
		if verifyErr != nil || len(claims.Scopes) != 1 || claims.Scopes[0] != scope {
			t.Fatalf("verify %s: %#v %v", scope, claims.Scopes, verifyErr)
		}
		if scope != "terminal:operate" && claims.AccountID != input.AccountID {
			t.Fatalf("shared %s omitted account binding: %#v", scope, claims)
		}
		if scope != "terminal:operate" && claims.ExpectedGeneration != input.ExpectedGeneration {
			t.Fatalf("shared %s omitted process generation: %#v", scope, claims)
		}
	}
	for _, scopes := range [][]string{nil, {"terminal:view", "terminal:control"}, {"terminal:admin"}, {"terminal:operate", "terminal:operate"}} {
		input := base
		input.Scopes = scopes
		if _, err := provider.SignCredential(input); err == nil {
			t.Fatalf("accepted scopes %#v", scopes)
		}
	}
	missingAccount := base
	missingAccount.AccountID = ""
	missingAccount.Scopes = []string{"terminal:view"}
	if _, err := provider.SignCredential(missingAccount); err == nil {
		t.Fatal("shared terminal credential accepted without account binding")
	}
	mismatchedAccount := base
	mismatchedAccount.AccountID = "other_account"
	mismatchedAccount.Scopes = []string{"terminal:control"}
	if _, err := provider.SignCredential(mismatchedAccount); err == nil {
		t.Fatal("shared terminal credential accepted a different account and user")
	}
}

func TestBrowserTerminalCredentialUsesBrowserAttachmentIdentity(t *testing.T) {
	provider, err := NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	base := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "usr_1", JTI: "jti_browser_terminal_1", IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "browser_terminal_operation", WorkspaceID: "personal", ActorAccountID: "usr_1", Scopes: []string{"terminal:view"}, EnvironmentID: "env_1", AccountID: "usr_1", MachineID: "machine_1", UserID: "usr_1", SessionID: "session_1", BrowserAttachmentID: "browser_attachment_1", BrowserPublicKeySHA256: strings.Repeat("A", 43), ExpectedGeneration: 4, PolicyGeneration: 2}
	token, err := provider.SignCredential(base)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, base.Issuer, base.CredentialClass, now)
	if err != nil || claims.BrowserAttachmentID != base.BrowserAttachmentID || claims.BrowserPublicKeySHA256 != base.BrowserPublicKeySHA256 || claims.CLIClientSessionID != "" || claims.PolicyGeneration != base.PolicyGeneration {
		t.Fatalf("browser credential bindings = %#v, %v", claims, err)
	}
	if _, err := provider.VerifyCredential(token, base.Issuer, "terminal_operation", now); err == nil {
		t.Fatal("browser credential accepted as a native terminal credential")
	}
	for _, mutate := range []func(*CredentialInput){
		func(in *CredentialInput) { in.BrowserAttachmentID = "" },
		func(in *CredentialInput) { in.BrowserPublicKeySHA256 = "" },
		func(in *CredentialInput) { in.CLIClientSessionID = "cli_1" },
		func(in *CredentialInput) { in.SourceMachineID = "machine_2" },
		func(in *CredentialInput) { in.PolicyGeneration = 0 },
		func(in *CredentialInput) { in.AccountID = "other" },
	} {
		invalid := base
		mutate(&invalid)
		if _, err := provider.SignCredential(invalid); err == nil {
			t.Fatalf("accepted invalid browser terminal binding: %#v", invalid)
		}
	}
}

func TestPreviewLaunchCredentialBindsLeaseAndTraceFields(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	provider, err := NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	input := CredentialInput{
		Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "user_1", JTI: "jti_preview_1",
		IssuedAt: now, ExpiresAt: now.Add(2 * time.Minute), CredentialClass: "preview_launch", Scopes: []string{"preview:launch"},
		EnvironmentID: "env_1", AccountID: "acct_1", MachineID: "machine_1", UserID: "user_1", ActorID: "user_1",
		OperationID: "operation_1", PreviewID: "prv_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", IdempotencyKey: "create_1",
		RequestID: "request_1", CorrelationID: "correlation_1", TargetScheme: "http", TargetAddress: "127.0.0.1:3000", AccessMode: "public",
		Endpoint: "https://abc.preview.example.test", LeaseDeadline: now.Add(time.Hour), LeaseETag: `"ptv1:preview_lease:cHJ2XzE:1"`,
		State: "allocating", AllocationState: "pending", EdgeState: "pending", OriginState: "unknown", CreatedAt: now, LastRenewedAt: now,
		ExpectedGeneration: 1, RequestHash: strings.Repeat("a", 64),
	}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, input.CredentialClass, now)
	if err != nil {
		t.Fatal(err)
	}
	if claims.AccountID != input.AccountID || claims.ActorID != input.ActorID || claims.PreviewID != input.PreviewID || claims.OperationID != input.OperationID || claims.OwnerSessionID != input.OwnerSessionID || claims.OwnerSessionKind != input.OwnerSessionKind || claims.LeaseETag != input.LeaseETag || claims.ExpectedGeneration != input.ExpectedGeneration || claims.RequestHash != input.RequestHash || claims.IdempotencyKey != input.IdempotencyKey || claims.RequestID != input.RequestID || claims.CorrelationID != input.CorrelationID {
		t.Fatalf("claims = %#v", claims)
	}
	for index, mutate := range []func(*CredentialInput){
		func(value *CredentialInput) { value.OwnerSessionKind = "" },
		func(value *CredentialInput) { value.OwnerSessionKind = "unknown" },
		func(value *CredentialInput) { value.IdempotencyKey = "" },
		func(value *CredentialInput) { value.RequestID = "" },
		func(value *CredentialInput) { value.CorrelationID = "" },
		func(value *CredentialInput) { value.RequestHash = strings.Repeat("b", 63) },
		func(value *CredentialInput) { value.ExpectedGeneration = 0 },
	} {
		invalid := input
		mutate(&invalid)
		if _, err := provider.SignCredential(invalid); err == nil {
			t.Fatalf("mutation %d accepted", index)
		}
	}
	if strings.Contains(token, "127.0.0.1:3000") {
		t.Fatal("credential unexpectedly exposed raw target address")
	}
	for _, mode := range []string{"private", "team"} {
		scoped := input
		scoped.AccessMode = mode
		scopedToken, err := provider.SignCredential(scoped)
		if err != nil {
			t.Fatalf("%s preview launch credential refused: %v", mode, err)
		}
		if _, err := provider.VerifyCredential(scopedToken, input.Issuer, input.CredentialClass, now); err != nil {
			t.Fatalf("%s preview launch credential not verifiable: %v", mode, err)
		}
	}
	// A shared (team-owned) machine's lease is capped at five minutes while the user's own deadline stays later;
	// the user deadline never ends before the lease (the store refuses that too), so only an earlier one is invalid.
	userDeadline := input.LeaseDeadline.Add(25 * time.Minute)
	shared := input
	shared.LeaseDeadline, shared.UserDeadline = now.Add(5*time.Minute), &userDeadline
	sharedToken, err := provider.SignCredential(shared)
	if err != nil {
		t.Fatalf("lease shorter than the user deadline refused: %v", err)
	}
	if _, err := provider.VerifyCredential(sharedToken, input.Issuer, input.CredentialClass, now); err != nil {
		t.Fatalf("lease shorter than the user deadline not verifiable: %v", err)
	}
	early := now.Add(time.Minute)
	shared.UserDeadline = &early
	if _, err := provider.SignCredential(shared); err == nil {
		t.Fatal("user deadline before the lease deadline accepted")
	}
	unknown := input
	unknown.AccessMode = "everyone"
	if _, err := provider.SignCredential(unknown); err == nil {
		t.Fatal("unknown access mode accepted")
	}
}

func TestSignCredentialSSHOperationIsNotInterchangeable(t *testing.T) {
	provider, err := New([]Key{{ID: "key-1", PrivateKey: testKey(1)}}, "key-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "usr_1", JTI: "jti_ssh_1", SourceMachineID: "machine_source", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "ssh_operation", WorkspaceID: "personal", ActorAccountID: "usr_1", Scopes: []string{"ssh:operate"}, EnvironmentID: "env_1", MachineID: "machine_1", UserID: "usr_1", CLIClientSessionID: "cli_1", OperationID: "operation_ssh_1"}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, "ssh_operation", now.Add(time.Minute))
	if err != nil || claims.OperationID != input.OperationID || claims.SourceMachineID != input.SourceMachineID {
		t.Fatalf("claims=%#v err=%v", claims, err)
	}
	missingSource := input
	missingSource.SourceMachineID = ""
	if _, err := provider.SignCredential(missingSource); err == nil {
		t.Fatal("missing source endpoint binding accepted")
	}
	if _, err := provider.VerifyCredential(token, input.Issuer, "exec_operation", now.Add(time.Minute)); err == nil {
		t.Fatal("ssh credential accepted as exec credential")
	}
	input.CredentialClass, input.Scopes = "exec_operation", []string{"exec:operate"}
	execToken, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.VerifyCredential(execToken, input.Issuer, "ssh_operation", now.Add(time.Minute)); err == nil {
		t.Fatal("exec credential accepted as ssh credential")
	}
}

func TestVerifyCredentialExpiryGraceIsExplicitAndBounded(t *testing.T) {
	now := time.Date(2026, 7, 25, 12, 0, 0, 0, time.UTC)
	provider, err := New([]Key{{ID: "key-1", PrivateKey: testKey(1)}}, "key-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	token, err := provider.SignCredential(CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-control", Subject: "helper_1", JTI: "jti_identity_1", IssuedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour), CredentialClass: "helper_identity", Scopes: []string{"helper:connect", "helper:renew"}, EnvironmentID: "env_1", HelperID: "helper_1", MachineID: "machine_1", KeyThumbprint: "sha256:key"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.VerifyCredential(token, "https://api.example.test", "helper_identity", now); err == nil {
		t.Fatal("strict verification accepted expired credential")
	}
	if _, err := provider.VerifyCredentialWithExpiryGrace(token, "https://api.example.test", "helper_identity", now, 2*time.Hour); err != nil {
		t.Fatalf("grace verification rejected credential: %v", err)
	}
	if _, err := provider.VerifyCredentialWithExpiryGrace(token, "https://api.example.test", "helper_identity", now, 30*time.Minute); err == nil {
		t.Fatal("grace verification accepted credential outside grace")
	}
}

func TestMachineControlCredentialRequiresAllMachineBindings(t *testing.T) {
	provider, err := NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-control", Subject: "mch_1", JTI: "mcc_1", IssuedAt: now, ExpiresAt: now.Add(time.Hour), CredentialClass: "machine_control", Scopes: []string{"machine:connect", "machine:renew"}, EnvironmentID: "env_1", MachineID: "mch_1", UserID: "usr_1", KeyThumbprint: "sha256:key", InstallationGeneration: 2, SessionGeneration: 3}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, "machine_control", now)
	if err != nil || claims.UserID != input.UserID || claims.MachineID != input.MachineID || claims.InstallationGeneration != 2 {
		t.Fatalf("claims=%+v err=%v", claims, err)
	}
	input.InstallationGeneration = 0
	if _, err := provider.SignCredential(input); err == nil {
		t.Fatal("credential without installation generation was accepted")
	}
	input.InstallationGeneration, input.SessionGeneration = 2, 0
	if _, err := provider.SignCredential(input); err == nil {
		t.Fatal("credential without session generation was accepted")
	}
}

func TestSignCredentialConfigSyncBindsAssignmentAndWarning(t *testing.T) {
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	provider, err := New([]Key{{ID: "key-config", PrivateKey: testKey(11)}}, "key-config", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	token, err := provider.SignCredential(CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "machine_1", JTI: "jti_config_1", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "config_sync", Scopes: []string{"config:pull", "config:apply", "config:report"}, EnvironmentID: "env_1", MachineID: "machine_1", InstallationGeneration: 2, AssignmentID: "assignment_1", WarningRevision: "warning_7"})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, "https://api.example.test", "config_sync", now)
	if err != nil || claims.AssignmentID != "assignment_1" || claims.WarningRevision != "warning_7" || claims.MachineID != "machine_1" || claims.InstallationGeneration != 2 {
		t.Fatalf("claims = %#v, %v", claims, err)
	}
	if _, err := provider.SignCredential(CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "machine_1", JTI: "jti_config_2", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "config_sync", Scopes: []string{"config:pull"}, EnvironmentID: "env_1", MachineID: "machine_1", InstallationGeneration: 2, AssignmentID: "assignment_1", WarningRevision: "warning_7"}); err == nil {
		t.Fatal("incomplete config scopes accepted")
	}
}

func TestSignRevocationUsesSeparateTypeAndScope(t *testing.T) {
	provider, _ := New([]Key{{ID: "key", PrivateKey: testKey(6)}}, "key", time.Minute)
	now := time.Unix(1_700_000_000, 0)
	token, err := provider.SignRevocation(RevocationInput{
		ProofInput: ProofInput{Issuer: "issuer", EnvironmentID: "env", UserID: "user", CLIClientSessionID: "client", JTI: "jti", Nonce: "nonce", IssuedAt: now, ExpiresAt: now.Add(time.Minute)},
		SessionIDs: []string{"session-1"}, Reason: "logout",
	})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	var header map[string]any
	var payload map[string]any
	decodeJSONPart(t, parts[0], &header)
	decodeJSONPart(t, parts[1], &payload)
	if header["typ"] != RevokeType || payload["reason"] != "logout" {
		t.Fatalf("header=%#v payload=%#v", header, payload)
	}
	if scope := payload["scope"].([]any); len(scope) != 1 || scope[0] != RevokeScope {
		t.Fatalf("scope=%#v", scope)
	}
}

func TestSignHealthUsesDedicatedTypeAndScope(t *testing.T) {
	provider, _ := New([]Key{{ID: "health-key", PrivateKey: testKey(9)}}, "health-key", time.Minute)
	now := time.Unix(1_700_000_000, 0)
	token, err := provider.SignHealth(ProofInput{
		Issuer: "https://paperboat.example", EnvironmentID: "env_1", UserID: "usr_1",
		CLIClientSessionID: "cls_1", JTI: "health-jti", Nonce: "health-nonce",
		IssuedAt: now, ExpiresAt: now.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	var header map[string]any
	var payload map[string]any
	decodeJSONPart(t, parts[0], &header)
	decodeJSONPart(t, parts[1], &payload)
	if header["typ"] != HealthType || header["kid"] != "health-key" {
		t.Fatalf("header=%#v", header)
	}
	if payload["aud"] != "t3-env:env_1" || payload["sub"] != "usr_1" || payload["environmentId"] != "env_1" || payload["clientSessionId"] != "cls_1" {
		t.Fatalf("payload=%#v", payload)
	}
	if scope := payload["scope"].([]any); len(scope) != 1 || scope[0] != HealthScope {
		t.Fatalf("scope=%#v", scope)
	}
}

func TestFileTransferCredentialIsSessionAndClientBound(t *testing.T) {
	provider, _ := New([]Key{{ID: "transfer-key", PrivateKey: testKey(10)}}, "transfer-key", time.Minute)
	now := time.Unix(1_700_000_000, 0)
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "usr_1", JTI: "jti_transfer_1", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "file_transfer", TransferMode: TransferModeAutomatic, MaxBytes: 1, Scopes: []string{"file:transfer"}, EnvironmentID: "env_1", MachineID: "machine_1", SourceMachineID: "machine_source", UserID: "usr_1", CLIClientSessionID: "cli_1", SessionID: "ses_1"}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, "file_transfer", now)
	if err != nil {
		t.Fatal(err)
	}
	if claims.CLIClientSessionID != "cli_1" || claims.SessionID != "ses_1" || len(claims.Scopes) != 1 || claims.Scopes[0] != "file:transfer" {
		t.Fatalf("claims=%#v", claims)
	}
	input.Scopes = []string{"file:stage"}
	if _, err := provider.SignCredential(input); err == nil {
		t.Fatal("accepted legacy scope")
	}
}

func TestFileTransferCredentialAllowsNoTerminalSession(t *testing.T) {
	now := time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)
	provider, err := New([]Key{{ID: "transfer-key", PrivateKey: testKey(11)}}, "transfer-key", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "usr_1", JTI: "jti_transfer_2", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "file_transfer", TransferMode: TransferModeAutomatic, MaxBytes: 1, Scopes: []string{"file:transfer"}, EnvironmentID: "env_1", MachineID: "machine_1", SourceMachineID: "machine_source", UserID: "usr_1", CLIClientSessionID: "cli_1"}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, "file_transfer", now)
	if err != nil {
		t.Fatal(err)
	}
	if claims.SessionID != "" || claims.SourceMachineID != input.SourceMachineID {
		t.Fatalf("claims=%+v", claims)
	}
}

func decodeJSONPart(t *testing.T, part string, target any) {
	t.Helper()
	if err := json.Unmarshal(mustDecode(t, part), target); err != nil {
		t.Fatal(err)
	}
}
func mustDecode(t *testing.T, value string) []byte {
	t.Helper()
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestFileTransferCredentialApprovalBinding(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	provider, err := New([]Key{{ID: "file-approval", PrivateKey: testKey(12)}}, "file-approval", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "member", JTI: "file-approval-credential", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "file_transfer", TransferMode: TransferModeAutomatic, MaxBytes: 1, Scopes: []string{"file:transfer"}, EnvironmentID: "environment", MachineID: "destination", SourceMachineID: "source", UserID: "member", CLIClientSessionID: "member-client", RequestID: "inbox_request", IdempotencyKey: "approved_batch", RequestHash: strings.Repeat("a", 64), ApprovedFiles: 2, ApprovedBytes: 3}
	t.Run("roundtrip", func(t *testing.T) {
		for _, binding := range []struct{ request, batch, digest string }{{input.RequestID, input.IdempotencyKey, input.RequestHash}, {"r", "b", input.RequestHash}, {strings.Repeat("r", 256), strings.Repeat("b", 128), input.RequestHash}, {"", "", ""}} {
			current := input
			current.RequestID, current.IdempotencyKey, current.RequestHash = binding.request, binding.batch, binding.digest
			if binding.request == "" {
				current.ApprovedFiles, current.ApprovedBytes = 0, 0
			}
			token, err := provider.SignCredential(current)
			if err != nil {
				t.Fatal(err)
			}
			claims, err := provider.VerifyCredential(token, input.Issuer, "file_transfer", now)
			if err != nil || claims.RequestID != binding.request || claims.IdempotencyKey != binding.batch || claims.RequestHash != binding.digest || claims.ApprovedFiles != current.ApprovedFiles || claims.ApprovedBytes != current.ApprovedBytes {
				t.Fatal("signed file credential lost or changed its exact approval binding")
			}
		}
	})
	invalid := map[string]func(*CredentialInput){
		"missing request":  func(in *CredentialInput) { in.RequestID = "" },
		"no files":         func(in *CredentialInput) { in.ApprovedFiles = 0 },
		"negative size":    func(in *CredentialInput) { in.ApprovedBytes = -1 },
		"files alone":      func(in *CredentialInput) { in.RequestID, in.IdempotencyKey, in.RequestHash = "", "", "" },
		"missing batch":    func(in *CredentialInput) { in.IdempotencyKey = "" },
		"missing digest":   func(in *CredentialInput) { in.RequestHash = "" },
		"request alone":    func(in *CredentialInput) { in.IdempotencyKey = ""; in.RequestHash = "" },
		"batch alone":      func(in *CredentialInput) { in.RequestID = ""; in.RequestHash = "" },
		"digest alone":     func(in *CredentialInput) { in.RequestID = ""; in.IdempotencyKey = "" },
		"long request":     func(in *CredentialInput) { in.RequestID = strings.Repeat("r", 257) },
		"long batch":       func(in *CredentialInput) { in.IdempotencyKey = strings.Repeat("b", 129) },
		"invalid request":  func(in *CredentialInput) { in.RequestID = "request/other" },
		"invalid batch":    func(in *CredentialInput) { in.IdempotencyKey = " batch" },
		"short digest":     func(in *CredentialInput) { in.RequestHash = strings.Repeat("a", 63) },
		"nonhex digest":    func(in *CredentialInput) { in.RequestHash = strings.Repeat("g", 64) },
		"uppercase digest": func(in *CredentialInput) { in.RequestHash = strings.Repeat("A", 64) },
	}
	baseToken, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range invalid {
		t.Run(name, func(t *testing.T) {
			current := input
			mutate(&current)
			if _, err := provider.SignCredential(current); err == nil {
				t.Error("signer accepted invalid approval binding")
			}
			var claims map[string]any
			decodeJSONPart(t, strings.Split(baseToken, ".")[1], &claims)
			claims["request_id"], claims["idempotency_key"], claims["request_hash"] = current.RequestID, current.IdempotencyKey, current.RequestHash
			claims["approved_files"], claims["approved_bytes"] = current.ApprovedFiles, current.ApprovedBytes
			token, err := provider.signClaims("paperboat-credential+jwt", claims)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := provider.VerifyCredential(token, input.Issuer, "file_transfer", now); err == nil {
				t.Error("verifier accepted invalid approval binding")
			}
		})
	}
}

func TestMachineServiceCredentialBindsRuntimeEpochs(t *testing.T) {
	provider, err := NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "caller", JTI: "native-machine-test", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "native_private", WorkspaceID: "personal", ActorAccountID: "caller", Scopes: []string{"private:native"}, EnvironmentID: "environment", AccountID: "caller", UserID: "caller", MachineID: "machine", CLIClientSessionID: "cli", AssignmentID: "access", OperationID: "machine-service-test", ResourceKind: "machine_service", ResourceID: "machine", RouteID: "tcp:5432", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:5432", ExpectedGeneration: 1, RouteGeneration: 2, TargetGeneration: 3, InstallationGeneration: 1, BootID: "boot-012345678901", PolicyGeneration: 2, AnnouncementGeneration: 3, Email: "ada@example.test", Name: "Ada"}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, "native_private", now)
	if err != nil || claims.Email != "ada@example.test" || claims.Name != "Ada" || claims.TokenName != "" || claims.BootID != input.BootID || claims.InstallationGeneration != 1 || claims.PolicyGeneration != 2 || claims.AnnouncementGeneration != 3 || claims.AssignmentID != "access" {
		t.Fatalf("runtime binding %+v %v", claims, err)
	}
	for name, change := range map[string]func(*CredentialInput){"wrong machine": func(v *CredentialInput) { v.ResourceID = "other" }, "wrong route": func(v *CredentialInput) { v.RouteID = "tcp:22" }, "missing boot": func(v *CredentialInput) { v.BootID = "" }, "missing policy": func(v *CredentialInput) { v.PolicyGeneration = 0 }, "non-machine epochs": func(v *CredentialInput) { v.ResourceKind = "tunnel" }, "a token with a person": func(v *CredentialInput) { v.TokenName = "nightly" }} {
		t.Run(name, func(t *testing.T) {
			bad := input
			change(&bad)
			if _, e := provider.SignCredential(bad); e == nil {
				t.Fatal("invalid native binding signed")
			}
		})
	}
}

func TestConfigCompareCredentialsBindOnlyExactRead(t *testing.T) {
	now := time.Now().UTC()
	provider, err := New([]Key{{ID: "key-1", PrivateKey: testKey(1)}}, "key-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "account", JTI: "token_compare", IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "config_compare", Scopes: []string{"config:compare"}, EnvironmentID: "environment", AccountID: "account", UserID: "account", MachineID: "machine", InstallationGeneration: 2, SourceMachineID: "source", CLIClientSessionID: "client", OperationID: "operation_compare", AssignmentID: "assignment", AssignmentVersion: 3, ConfigPath: "settings/editor", ConflictRevision: strings.Repeat("a", 64), ExpectedRemoteRevision: "remote"}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, "config_compare", now)
	if err != nil || claims.AssignmentVersion != 3 || claims.ConfigPath != input.ConfigPath || claims.AssignmentID != input.AssignmentID || claims.InstallationGeneration != 2 || claims.SessionID != "" {
		t.Fatalf("compare bindings lost: %v", err)
	}
	for _, modify := range []func(*CredentialInput){func(in *CredentialInput) { in.Scopes = []string{"terminal:operate"} }, func(in *CredentialInput) { in.ConfigPath = "" }, func(in *CredentialInput) { in.AssignmentVersion = 0 }, func(in *CredentialInput) { in.SourceMachineID = "" }, func(in *CredentialInput) { in.InstallationGeneration = 0 }, func(in *CredentialInput) { in.AccountID = "other" }} {
		changed := input
		modify(&changed)
		if _, err = provider.SignCredential(changed); err == nil {
			t.Fatal("incomplete/elevated comparison credential minted")
		}
	}
}

func TestProcessCredentialContextIsSignedAndRequiredBeforeLaunch(t *testing.T) {
	provider, err := NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for class, scope := range map[string]string{"terminal_operation": "terminal:operate", "exec_operation": "exec:operate", "ssh_operation": "ssh:operate", "browser_terminal_operation": "terminal:operate"} {
		t.Run(class, func(t *testing.T) {
			input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "account", JTI: "token_context", IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: class, Scopes: []string{scope}, EnvironmentID: "environment", AccountID: "account", UserID: "account", WorkspaceID: "team_creation", ActorAccountID: "account", MachineID: "machine", CLIClientSessionID: "client", SessionID: "terminal", OperationID: "operation_context", BrowserAttachmentID: "attachment", BrowserPublicKeySHA256: strings.Repeat("A", 43), ExpectedGeneration: 1, PolicyGeneration: 1}
			if class == "exec_operation" || class == "ssh_operation" {
				input.SourceMachineID = "source-machine"
			}
			if class == "browser_terminal_operation" {
				input.CLIClientSessionID = ""
			}
			token, err := provider.SignCredential(input)
			if err != nil {
				t.Fatal(err)
			}
			claims, err := provider.VerifyCredential(token, input.Issuer, class, now)
			if err != nil || claims.WorkspaceID != input.WorkspaceID || claims.ActorAccountID != input.ActorAccountID {
				t.Fatalf("process context was not authenticated: %v", err)
			}
			for _, mutate := range []func(*CredentialInput){func(in *CredentialInput) { in.WorkspaceID = "" }, func(in *CredentialInput) { in.ActorAccountID = "" }, func(in *CredentialInput) { in.ActorAccountID = "other-account" }} {
				invalid := input
				mutate(&invalid)
				if _, err := provider.SignCredential(invalid); err == nil {
					t.Fatal("missing or different launch context accepted")
				}
			}
		})
	}
}

func TestBrowserGuestContextDoesNotInventAccountLaunchAuthority(t *testing.T) {
	provider, err := NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "guest_session", JTI: "guest_context", IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "browser_terminal_operation", Scopes: []string{"terminal:control"}, EnvironmentID: "environment", AccountID: "guest_session", UserID: "guest_session", WorkspaceID: "team_creation", MachineID: "machine", SessionID: "terminal", BrowserAttachmentID: "attachment", BrowserPublicKeySHA256: strings.Repeat("A", 43), ExpectedGeneration: 1, PolicyGeneration: 1}
	token, err := provider.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, input.Issuer, input.CredentialClass, now)
	if err != nil || claims.ActorAccountID != "" || claims.WorkspaceID != input.WorkspaceID {
		t.Fatalf("guest read/control context = %v", err)
	}
	input.Scopes = []string{"terminal:operate"}
	if _, err := provider.SignCredential(input); err == nil {
		t.Fatal("anonymous guest received launch authority")
	}
}

func TestInboxCredentialsBindOneFileOneOperationAndAreNotInterchangeable(t *testing.T) {
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	provider, err := NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	read := CredentialInput{
		Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "user_1", JTI: "jti_inbox_1",
		IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "inbox_read", Scopes: []string{"inbox:read"},
		EnvironmentID: "env_1", AccountID: "acct_1", MachineID: "machine_1", UserID: "user_1", ActorID: "user_1",
		OperationID: "operation_inbox_1", ResourceKind: InboxResourceKind, ResourceID: "0123456789abcdef",
		RequestID: "request_1", CorrelationID: "correlation_1",
	}
	token, err := provider.SignCredential(read)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := provider.VerifyCredential(token, read.Issuer, "inbox_read", now)
	if err != nil || claims.MachineID != "machine_1" || claims.ResourceID != read.ResourceID || claims.OperationID != read.OperationID || claims.IdempotencyKey != "" {
		t.Fatalf("claims = %#v err=%v", claims, err)
	}
	// A read credential is not a delete credential, and the other way round.
	if _, err := provider.VerifyCredential(token, read.Issuer, "inbox_delete", now); err == nil {
		t.Fatal("inbox_read verified as inbox_delete")
	}
	remove := read
	remove.CredentialClass, remove.Scopes, remove.JTI, remove.IdempotencyKey = "inbox_delete", []string{"inbox:delete"}, "jti_inbox_2", "delete_1"
	deleteToken, err := provider.SignCredential(remove)
	if err != nil {
		t.Fatal(err)
	}
	if claims, err := provider.VerifyCredential(deleteToken, remove.Issuer, "inbox_delete", now); err != nil || claims.IdempotencyKey != "delete_1" {
		t.Fatalf("delete claims = %#v err=%v", claims, err)
	}
	for name, mutate := range map[string]func(*CredentialInput){
		"no file":        func(in *CredentialInput) { in.ResourceID = "" },
		"wrong kind":     func(in *CredentialInput) { in.ResourceKind = "tunnel" },
		"no operation":   func(in *CredentialInput) { in.OperationID = "" },
		"actor mismatch": func(in *CredentialInput) { in.Subject = "someone_else" },
		"no machine":     func(in *CredentialInput) { in.MachineID = "" },
		"no trace":       func(in *CredentialInput) { in.RequestID = "" },
		"scope mismatch": func(in *CredentialInput) { in.Scopes = []string{"inbox:delete"} },
		"ttl too long":   func(in *CredentialInput) { in.ExpiresAt = now.Add(10 * time.Minute) },
	} {
		invalid := read
		mutate(&invalid)
		if _, err := provider.SignCredential(invalid); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	list := read
	list.CredentialClass, list.Scopes, list.JTI, list.ResourceKind, list.ResourceID = "inbox_list", []string{"inbox:list"}, "jti_inbox_3", InboxListResourceKind, "machine_1"
	listToken, err := provider.SignCredential(list)
	if err != nil {
		t.Fatal(err)
	}
	if claims, err := provider.VerifyCredential(listToken, list.Issuer, "inbox_list", now); err != nil || claims.ResourceID != "machine_1" {
		t.Fatalf("list claims = %#v err=%v", claims, err)
	}
	if _, err := provider.VerifyCredential(listToken, list.Issuer, "inbox_read", now); err == nil {
		t.Fatal("inbox_list verified as inbox_read")
	}
	for name, mutate := range map[string]func(*CredentialInput){
		"list of a file kind":     func(in *CredentialInput) { in.ResourceKind = InboxResourceKind },
		"list of another machine": func(in *CredentialInput) { in.ResourceID = "machine_2" },
	} {
		invalid := list
		mutate(&invalid)
		if _, err := provider.SignCredential(invalid); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	readAsList := read
	readAsList.ResourceKind = InboxListResourceKind
	if _, err := provider.SignCredential(readAsList); err == nil {
		t.Error("inbox_read with the listing resource accepted")
	}
	hold := read
	hold.CredentialClass, hold.Scopes, hold.JTI, hold.SessionID, hold.DeliveryClientID = "inbox_hold", []string{"inbox:hold"}, "jti_inbox_4", "delivery_1", "app_1"
	hold.TransferMode, hold.MaxBytes = TransferModeAutomatic, 2000
	holdToken, err := provider.SignCredential(hold)
	if err != nil {
		t.Fatal(err)
	}
	if claims, err := provider.VerifyCredential(holdToken, hold.Issuer, "inbox_hold", now); err != nil || claims.SessionID != "delivery_1" || claims.DeliveryClientID != "app_1" || claims.MaxBytes != 2000 || claims.ResourceID != read.ResourceID {
		t.Fatalf("hold claims = %#v err=%v", claims, err)
	}
	for name, mutate := range map[string]func(*CredentialInput){
		"hold for no app":        func(in *CredentialInput) { in.DeliveryClientID = "" },
		"hold under no delivery": func(in *CredentialInput) { in.SessionID = "" },
		"hold without a limit":   func(in *CredentialInput) { in.TransferMode, in.MaxBytes = "", 0 },
		"unlimited hold":         func(in *CredentialInput) { in.TransferMode, in.MaxBytes = TransferModeUnlimited, 0 },
	} {
		invalid := hold
		mutate(&invalid)
		if _, err := provider.SignCredential(invalid); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	noKey := remove
	noKey.IdempotencyKey = ""
	if _, err := provider.SignCredential(noKey); err == nil {
		t.Error("inbox_delete without an idempotency key accepted")
	}
}

// Prior art: teleport lib/auth/rotate.go (signing keys leave service through a phased change).
func TestWithdrawnKeyIsRefusedAtOnceAndPublished(t *testing.T) {
	now := time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)
	const issuer = "https://api.example.test"
	input := CredentialInput{Issuer: issuer, Audience: "paperboat-enrollment", Subject: "env_1", JTI: "jti_enroll_w", IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute), CredentialClass: "helper_enrollment", Scopes: []string{"helper:enroll"}, EnvironmentID: "env_1", AccountID: "user_1", EnrollmentID: "enr_1"}
	previous, err := New([]Key{{ID: "previous", PrivateKey: testKey(4)}}, "previous", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	token, err := previous.SignCredential(input)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := New([]Key{{ID: "current", PrivateKey: testKey(3)}, {ID: "previous", PrivateKey: testKey(4)}}, "current", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.VerifyCredential(token, issuer, "helper_enrollment", now); err != nil {
		t.Fatalf("previous key before withdrawal = %v", err)
	}
	if err := provider.Withdraw([]string{"previous"}); err != nil {
		t.Fatal(err)
	}
	var verr CredentialVerificationError
	if _, err := provider.VerifyCredential(token, issuer, "helper_enrollment", now); !errors.As(err, &verr) || verr.Code != CredentialKeyUnknown {
		t.Fatalf("withdrawn key verification = %v, want %s", err, CredentialKeyUnknown)
	}
	recorder := httptest.NewRecorder()
	provider.ServeHTTP(recorder, httptest.NewRequest("GET", "/.well-known/jwks.json", nil))
	if got := recorder.Header().Get("Cache-Control"); got != "public, max-age=3600" {
		t.Fatalf("cache-control = %q", got)
	}
	var body struct {
		Keys      []map[string]string `json:"keys"`
		Withdrawn []string            `json:"withdrawn_key_ids"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Keys) != 1 || body.Keys[0]["kid"] != "current" || len(body.Withdrawn) != 1 || body.Withdrawn[0] != "previous" {
		t.Fatalf("trust document keys=%#v withdrawn=%#v", body.Keys, body.Withdrawn)
	}
}

func TestWithdrawRefusesActiveAndEmptyKeys(t *testing.T) {
	provider, err := New([]Key{{ID: "current", PrivateKey: testKey(3)}, {ID: "previous", PrivateKey: testKey(4)}}, "current", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Withdraw([]string{"current"}); err == nil {
		t.Fatal("active key withdrawn")
	}
	if err := provider.Withdraw([]string{" "}); err == nil {
		t.Fatal("empty key id withdrawn")
	}
	if err := provider.Withdraw(nil); err != nil {
		t.Fatalf("no withdrawals = %v", err)
	}
	recorder := httptest.NewRecorder()
	provider.ServeHTTP(recorder, httptest.NewRequest("GET", "/.well-known/jwks.json", nil))
	if strings.Contains(recorder.Body.String(), "withdrawn_key_ids") {
		t.Fatalf("trust document without withdrawals must not change shape: %s", recorder.Body.String())
	}
}

func TestMaxAgeIsRequired(t *testing.T) {
	if _, err := New([]Key{{ID: "key", PrivateKey: testKey(5)}}, "key", 0); err == nil {
		t.Fatal("trust document without a max age accepted")
	}
}

// Prior art: tailscale control/controlclient/map.go (a held long-poll answers with the changes since the
// node's last map); here every answer, including "unchanged", is signed and bound to its request.
func TestSignMachineEventsCarriesKindTopicsAndRequestBinding(t *testing.T) {
	provider, err := New([]Key{{ID: "events-key", PrivateKey: testKey(14)}}, "events-key", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	hash := strings.Repeat("ab", 32)
	decode := func(token string) map[string]any {
		t.Helper()
		parts := strings.Split(token, ".")
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatal(err)
		}
		var claims map[string]any
		if err := json.Unmarshal(payload, &claims); err != nil {
			t.Fatal(err)
		}
		return claims
	}
	unchanged, err := provider.SignMachineEvents(MachineEventsAnswer{Issuer: "https://api.example.test", MachineID: "machine_01", RequestSHA256: hash, IssuedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	claims := decode(unchanged)
	if claims["kind"] != "unchanged" || claims["topics"] == nil || len(claims["topics"].(map[string]any)) != 0 || claims["request_sha256"] != hash || claims["aud"] != "machine:machine_01" {
		t.Fatalf("unchanged claims = %v", claims)
	}
	if got := claims["exp"].(float64) - claims["iat"].(float64); got != float64(MachineEventsAnswerLifetime/time.Second) {
		t.Fatalf("answer lifetime = %v seconds", got)
	}
	changed, err := provider.SignMachineEvents(MachineEventsAnswer{Issuer: "https://api.example.test", MachineID: "machine_01", RequestSHA256: hash, Topics: map[string]int64{"peer_network": 7}, IssuedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if claims := decode(changed); claims["kind"] != "changed" || claims["topics"].(map[string]any)["peer_network"] != float64(7) {
		t.Fatalf("changed claims = %v", claims)
	}
	for name, input := range map[string]MachineEventsAnswer{
		"no issuer":     {MachineID: "machine_01", RequestSHA256: hash, IssuedAt: now},
		"no machine":    {Issuer: "https://api.example.test", RequestSHA256: hash, IssuedAt: now},
		"short hash":    {Issuer: "https://api.example.test", MachineID: "machine_01", RequestSHA256: "ab", IssuedAt: now},
		"upper hash":    {Issuer: "https://api.example.test", MachineID: "machine_01", RequestSHA256: strings.Repeat("AB", 32), IssuedAt: now},
		"no issue time": {Issuer: "https://api.example.test", MachineID: "machine_01", RequestSHA256: hash},
	} {
		if _, err := provider.SignMachineEvents(input); err == nil {
			t.Errorf("%s: answer signed", name)
		}
	}
}

// Ids withdrawn elsewhere (an operator's signing-key revocation) join the provider's own, sorted and without duplicates.
func TestJWKSJSONMergesRevokedKeyIDs(t *testing.T) {
	provider, err := New([]Key{{ID: "current", PrivateKey: testKey(3)}, {ID: "previous", PrivateKey: testKey(4)}}, "current", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Withdraw([]string{"previous"}); err != nil {
		t.Fatal(err)
	}
	raw, err := provider.JWKSJSON("zeta", "previous", "alpha", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Withdrawn []string `json:"withdrawn_key_ids"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || !slices.Equal(body.Withdrawn, []string{"alpha", "previous", "zeta"}) {
		t.Fatalf("withdrawn = %v, %v", body.Withdrawn, err)
	}
}

// The merged withdrawn list is capped at what clients accept: a total over it is an error, not a document every client refuses.
func TestJWKSJSONRefusesMoreWithdrawnIDsThanClientsAccept(t *testing.T) {
	provider, err := New([]Key{{ID: "current", PrivateKey: testKey(3)}}, "current", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, jwks.MaxKeys)
	for i := range jwks.MaxKeys - 1 {
		ids = append(ids, fmt.Sprintf("old-%03d", i))
	}
	if err := provider.Withdraw(ids); err != nil {
		t.Fatal(err)
	}
	raw, err := provider.JWKSJSON("revoked-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := new(jwks.Trust).Apply(raw); err != nil {
		t.Fatalf("document at the cap is refused by clients: %v", err)
	}
	if _, err := provider.JWKSJSON("revoked-a", "revoked-b"); err == nil {
		t.Fatal("document over the cap was served")
	}
}

func TestCheckRevocable(t *testing.T) {
	provider, err := New([]Key{{ID: "current", PrivateKey: testKey(3)}, {ID: "previous", PrivateKey: testKey(4)}, {ID: "gone", PrivateKey: testKey(5)}}, "current", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Withdraw([]string{"gone"}); err != nil {
		t.Fatal(err)
	}
	for id, ok := range map[string]bool{"previous": true, "gone": true, "current": false, "unknown": false, strings.Repeat("k", 200): false, "bad kid\n": false} {
		if got := provider.CheckRevocable(id) == nil; got != ok {
			t.Errorf("CheckRevocable(%q) ok = %v, want %v", id, got, ok)
		}
	}
}

// The visitor assertion is a typed EdDSA JWT for one hostname that an app verifies with the published
// JWKS; it is short-lived and refuses a missing audience.
func TestSignVisitorAssertion(t *testing.T) {
	provider, err := New([]Key{{ID: "visitor-key", PrivateKey: testKey(32)}}, "visitor-key", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	token, err := provider.SignVisitorAssertion("https://api.example.test", "app.example.test", "account_1", "dev@example.test", "Dev Example", "team_1", now, now.Add(MaxProofTTL))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	var header, claims map[string]any
	decodeJSONPart(t, parts[0], &header)
	decodeJSONPart(t, parts[1], &claims)
	if header["alg"] != "EdDSA" || header["typ"] != VisitorAssertionType || header["kid"] != "visitor-key" {
		t.Fatalf("header = %#v", header)
	}
	if claims["aud"] != "app.example.test" || claims["sub"] != "account_1" || claims["email"] != "dev@example.test" || claims["name"] != "Dev Example" || claims["team_id"] != "team_1" || claims["exp"] != float64(now.Add(MaxProofTTL).Unix()) {
		t.Fatalf("claims = %#v", claims)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !ed25519.Verify(testKey(32).Public().(ed25519.PublicKey), []byte(parts[0]+"."+parts[1]), signature) {
		t.Fatal("signature does not verify with the published key")
	}
	if _, err := provider.SignVisitorAssertion("https://api.example.test", "", "account_1", "", "", "", now, now.Add(time.Minute)); err == nil {
		t.Fatal("signed an assertion without an audience")
	}
	if _, err := provider.SignVisitorAssertion("https://api.example.test", "app.example.test", "account_1", "", "", "", now, now.Add(MaxProofTTL+time.Second)); err == nil {
		t.Fatal("signed an assertion longer than MaxProofTTL")
	}
}

// connector_admission was retired with the endpoint that issued it: nothing may sign one.
func TestRetiredConnectorAdmissionClassIsNotSigned(t *testing.T) {
	provider, err := New([]Key{{ID: "retired-key", PrivateKey: testKey(12)}}, "retired-key", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	input := CredentialInput{Issuer: "https://api.example.test", Audience: "paperboat-edge", Subject: "machine_1", JTI: "jti_retired_1", IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "connector_admission", Scopes: []string{"connector:admit"}, MachineID: "machine_1", InstallationGeneration: 1, ConnectorID: "runtime", EdgeNodeID: "edge_1"}
	if _, err := provider.SignCredential(input); err == nil {
		t.Fatal("signed a retired connector_admission credential")
	}
}

// A tunnel_create credential names one machine, the person it belongs to and one request body, for at most two minutes.
func TestTunnelCreateCredentialIsBoundToMachinePersonAndBody(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	provider, err := NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	valid := CredentialInput{
		Issuer: "https://api.example.test", Audience: "paperboat-machine", Subject: "user_1", JTI: "jti_tunnel_1",
		IssuedAt: now, ExpiresAt: now.Add(time.Minute), CredentialClass: "tunnel_create", Scopes: []string{"tunnel:create"},
		EnvironmentID: "env_1", AccountID: "user_1", MachineID: "machine_1", UserID: "user_1", ActorID: "user_1",
		OperationID: "operation_1", IdempotencyKey: "key_1", RequestHash: strings.Repeat("a", 64), RequestID: "request_1", CorrelationID: "correlation_1",
	}
	token, err := provider.SignCredential(valid)
	if err != nil {
		t.Fatal(err)
	}
	if claims, err := provider.VerifyCredential(token, valid.Issuer, "tunnel_create", now); err != nil || claims.MachineID != "machine_1" || claims.RequestHash != valid.RequestHash || claims.IdempotencyKey != "key_1" {
		t.Fatalf("claims=%+v err=%v", claims, err)
	}
	if _, err := provider.VerifyCredential(token, valid.Issuer, "preview_launch", now); err == nil {
		t.Error("tunnel_create verified as preview_launch")
	}
	for name, change := range map[string]func(*CredentialInput){
		"no machine":       func(in *CredentialInput) { in.MachineID = "" },
		"someone else":     func(in *CredentialInput) { in.ActorID = "user_2" },
		"no body":          func(in *CredentialInput) { in.RequestHash = "" },
		"no request key":   func(in *CredentialInput) { in.IdempotencyKey = "" },
		"no operation":     func(in *CredentialInput) { in.OperationID = "" },
		"another scope":    func(in *CredentialInput) { in.Scopes = []string{"preview:launch"} },
		"valid for longer": func(in *CredentialInput) { in.ExpiresAt = now.Add(10 * time.Minute) },
	} {
		invalid := valid
		change(&invalid)
		if _, err := provider.SignCredential(invalid); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
