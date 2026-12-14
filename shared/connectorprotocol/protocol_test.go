package connectorprotocol

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestProtocolErrorDoesNotFormatWrappedCause(t *testing.T) {
	cause := errors.New("private credential must not appear")
	err := CodeError(ErrSnapshotRejected, ReasonMalformed, true, cause)
	if !errors.Is(err, cause) {
		t.Fatal("typed protocol error lost its wrapped cause")
	}
	if strings.Contains(err.Error(), "private credential") {
		t.Fatalf("protocol error exposed wrapped cause: %q", err.Error())
	}
}

// privateProtocolCause counts how often its message is read: an exported protocol error must never format it.
type privateProtocolCause struct{ calls int }

func (c *privateProtocolCause) Error() string { c.calls++; return "private credential" }

func TestProtocolFailureExportsFiniteLabelsWithoutFormattingCause(t *testing.T) {
	private := &privateProtocolCause{}
	failure := &Error{Code: CodeSnapshotRejected, Reason: ReasonMalformed, Cause: private}
	if failure.Error() != string(CodeSnapshotRejected) || private.calls != 0 || !errors.Is(failure, private) {
		t.Fatalf("failure formatted or lost its cause: %q, %d calls", failure.Error(), private.calls)
	}
	unknown := &Error{Code: "PRIVATE_code", Reason: "PRIVATE_reason", Cause: private}
	if unknown.Error() != "connector operation failed" || private.calls != 0 || !errors.Is(unknown, private) {
		t.Fatalf("an unowned code escaped or the cause was lost: %q, %d calls", unknown.Error(), private.calls)
	}
	var absent *Error
	if absent.Error() != "" || absent.Unwrap() != nil {
		t.Fatal("a typed nil error is not empty")
	}
}

func TestIdentityThumbprintUsesCanonicalRFC7638JWK(t *testing.T) {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	thumbprint, err := IdentityThumbprint(private.Public().(ed25519.PublicKey))
	if err != nil || len(thumbprint) != 43 {
		t.Fatalf("thumbprint=%q err=%v", thumbprint, err)
	}
	if _, err := IdentityThumbprint(private.Public().(ed25519.PublicKey)[:ed25519.PublicKeySize-1]); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("short public key error=%v", err)
	}
}

func testConfigPayload(generation uint64, hostname string) []byte {
	return []byte(fmt.Sprintf(`{"schema":"paperboat.preview-tunnel/v1","kind":"tunnel_config_snapshot","tunnel_id":"tunnel_1","generation":%d,"name":"demo","desired_state":"active","access_mode":"public","stable_endpoint":"https://123e4567-e89b-42d3-a456-426614174000.tunnels.example.test","stable_endpoint_id":"endpoint_123e4567-e89b-42d3-a456-426614174000","expires_at":null,"routes":[{"id":"route_1","name":"default","protocol":"http","match_type":"exact","match_hostname":"%s","path_prefix":null,"origin_scheme":"http","origin_address":"127.0.0.1:3000","preserve_host":true,"host_override":null,"tls_verification":"not_applicable","tls_server_name":null,"mtls_credential_reference":null,"connect_timeout_ms":10000,"idle_timeout_ms":90000,"max_concurrent_streams":128,"desired_state":"active"}]}`, generation, hostname))
}

func TestCanonicalHashUsesSortedKeysAndJSONNumbers(t *testing.T) {
	payload := []byte(`{"routes":[{"weight":1.25,"port":80}],"generation":7}`)
	canonical, err := canonicalJSON(payload, MaxSnapshotBytes)
	if err != nil {
		t.Fatal(err)
	}
	const wantCanonical = `{"generation":7,"routes":[{"port":80,"weight":1.25}]}`
	if string(canonical) != wantCanonical {
		t.Fatalf("canonical payload=%s", canonical)
	}
}

func TestSecretBearingPayloadsAreRejected(t *testing.T) {
	for _, payload := range []string{
		`{"headers":{"Authorization":"Bearer x"}}`,
		`{"api_key":"x"}`,
		`{"url":"https://user:password@example.test/path"}`,
		`{"url":"https://example.test/path?token=x"}`,
	} {
		if _, err := canonicalJSON([]byte(payload), MaxSnapshotBytes); err == nil {
			t.Fatalf("secret payload accepted: %s", payload)
		}
	}
	// An mTLS client identity belongs to an https origin: the route is https with system verification.
	safe := strings.Replace(string(testConfigPayload(1, "preview.example.test")), `"mtls_credential_reference":null`, `"mtls_credential_reference":"keychain://paperboat/connectors/connector_1"`, 1)
	safe = strings.Replace(strings.Replace(safe, `"origin_scheme":"http"`, `"origin_scheme":"https"`, 1), `"tls_verification":"not_applicable"`, `"tls_verification":"system"`, 1)
	if _, err := ParseConfigSnapshot([]byte(safe), "tunnel_1", 1); err != nil {
		t.Fatalf("safe reference rejected: %v", err)
	}
}

// validIdentifierText must stay the same grammar as identifierPattern.
func TestValidIdentifierTextMatchesTheRegexp(t *testing.T) {
	alphabet := "aZ09._:-@ /\x00é"
	seed := uint64(7)
	check := func(v string) {
		if got, want := validIdentifierText(v), identifierPattern.MatchString(v); got != want {
			t.Fatalf("validIdentifierText(%q) = %v, regexp says %v", v, got, want)
		}
	}
	for _, v := range []string{"", "a", "-a", ".a", "a.", "a:b", strings.Repeat("a", 128), strings.Repeat("a", 129), "é", "a b"} {
		check(v)
	}
	for i := 0; i < 20000; i++ {
		var b strings.Builder
		for n := int(seed % 12); n > 0; n-- {
			seed = seed*6364136223846793005 + 1442695040888963407
			b.WriteByte(alphabet[(seed>>33)%uint64(len(alphabet))])
		}
		check(b.String())
	}
}

func TestPublicStreamSnapshotAccessBoundary(t *testing.T) {
	for _, protocol := range []string{"tcp", "tls"} {
		payload := strings.NewReplacer(`"protocol":"http"`, `"protocol":"`+protocol+`"`, `"match_type":"exact"`, `"match_type":"managed_exact"`, `"origin_scheme":"http"`, `"origin_scheme":"tcp"`, `"preserve_host":true`, `"preserve_host":false`).Replace(string(testConfigPayload(1, "preview.example.test")))
		if _, err := ParseConfigSnapshot([]byte(payload), "tunnel_1", 1); err != nil {
			t.Fatalf("%s public snapshot: %v", protocol, err)
		}
		for _, mode := range []string{"private", "team"} {
			restricted := strings.Replace(payload, `"access_mode":"public"`, `"access_mode":"`+mode+`"`, 1)
			if _, err := ParseConfigSnapshot([]byte(restricted), "tunnel_1", 1); err == nil {
				t.Fatalf("%s accepted %s snapshot", protocol, mode)
			}
		}
	}
}
