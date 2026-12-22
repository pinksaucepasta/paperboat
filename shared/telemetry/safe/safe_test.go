package safe

import (
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/redact"
)

func TestBoundedStringRedactsBoundsAndRejectsEmpty(t *testing.T) {
	got, err := BoundedString("authorization=Bearer abc customer.example.com route_customer123 ok", 64, true)
	if err != nil || strings.Contains(got, "customer") || strings.Contains(got, "abc") || !strings.Contains(got, RedactedValue) {
		t.Fatalf("BoundedString = %q, %v", got, err)
	}
	long, _ := BoundedString(strings.Repeat("界", 100), 10, true)
	if len(long) > 10 || strings.ContainsRune(long, '�') {
		t.Fatalf("not truncated on a rune boundary: %q", long)
	}
	if _, err := BoundedString("  \n", 10, true); errorCodeOf(err) != ErrorInvalidString {
		t.Fatalf("empty required string error = %v", err)
	}
	if _, err := BoundedString("x", 0, false); errorCodeOf(err) != ErrorInvalidString {
		t.Fatalf("zero bound error = %v", err)
	}
}

func TestOpaqueIDAcceptsMintedIDsAndRejectsSecretsAndHostnames(t *testing.T) {
	for _, ok := range []string{"corr_01", "5b8a43c1-574f-4c56-94e1-a1adf6fc2c83", "tun_existing_01"} {
		if !OpaqueID(ok) || !CorrelationID(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "ab", "Bearer-secret", "customer.example.com", "pbce_abc", "token_01", "a/b"} {
		if OpaqueID(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// opaqueIDFull is OpaqueID as it was: every secret rule over the value.
func opaqueIDFull(value string) bool {
	if len(value) < 3 || len(value) > 128 {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "pbce_") || strings.HasPrefix(lower, "pbnative_") {
		return false
	}
	for _, marker := range []string{"bearer", "password", "passwd", "secret", "token", "credential", "private_key", "api_key", "client_secret"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	for _, rule := range secretStringRedactions {
		if rule.Pattern.MatchString(value) {
			return false
		}
	}
	return true
}

// The guarded OpaqueID must answer exactly as running every rule did, for ordinary ids and for every token shape the rules know.
func TestOpaqueIDGuardAgreesWithEveryRule(t *testing.T) {
	cases := []string{"route_load_a12", "endpoint_load_a7", "session_load_9", "ghost_route_1", "sk_live_" + strings.Repeat("a", 16), "sk_test_" + strings.Repeat("Z9", 8),
		"ghp_" + strings.Repeat("a", 20), "gho_" + strings.Repeat("b", 25), "xoxb-" + strings.Repeat("1", 10), "AKIA" + strings.Repeat("A", 16), "ASIA" + strings.Repeat("9", 16),
		"AKIA" + strings.Repeat("A", 15), "xyz-AKIAAAAAAAAAAAAAAAA-xyz", "x_" + "sk_live_" + strings.Repeat("a", 16), "eyJ" + strings.Repeat("a", 30), "abc", "ab", ""}
	alphabet := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
	seed := uint64(1)
	for i := 0; i < 20000; i++ {
		var b strings.Builder
		for n := 3 + int(seed%40); n > 0; n-- {
			seed = seed*6364136223846793005 + 1442695040888963407
			b.WriteByte(alphabet[(seed>>33)%uint64(len(alphabet))])
		}
		cases = append(cases, b.String())
	}
	for _, c := range cases {
		if got, want := OpaqueID(c), opaqueIDFull(c); got != want {
			t.Fatalf("OpaqueID(%q) = %v, every rule says %v", c, got, want)
		}
	}
}

// The rules before firstTokenRule must not match anything OpaqueID's alphabet can spell, or the guard would skip them wrongly.
func TestRulesBeforeFirstTokenRuleNeedCharactersOutsideTheAlphabet(t *testing.T) {
	probes := []string{"authorization", "Bearer", "BASIC", "token", "password", "cookie", "set_cookie", "credential_ref", "private_key", "api-key", "signed_url", "client_secret",
		"BEGINPRIVATEKEY", "authorization_token_password_secret", "-----BEGIN-PRIVATE-KEY-----END-PRIVATE-KEY-----", "Bearer-abc", "token_abc", "password-abc"}
	for _, rule := range secretStringRedactions[:firstTokenRule] {
		for _, p := range probes {
			if rule.Pattern.MatchString(p) {
				t.Fatalf("rule %s matches %q, a value of OpaqueID's alphabet", rule.Pattern, p)
			}
		}
	}
}

// Text plainWords lets past the rules must be text the rules would have left alone: checked on random sentences built from the words
// the rules look for, so a new rule that matches plain words fails here.
func TestPlainWordsAgreesWithEveryRule(t *testing.T) {
	words := []string{"request", "completed", "Bearer", "BASIC", "token", "password", "Authorization", "cookie", "secret", "BEGIN", "PRIVATE", "KEY", "eyJ", "AKIA",
		"AKIA" + strings.Repeat("A", 16), "ASIA" + strings.Repeat("9", 16), "com", "home", "Users", "machine", "session", "http", "ghp", "xoxb", "sk", "live", "a", "7", "", "x.yz", ".", "a_b"}
	seed, plain := uint64(1), 0
	next := func(n int) int {
		seed = seed*6364136223846793005 + 1442695040888963407
		return int((seed >> 33) % uint64(n))
	}
	for range 20000 {
		var parts []string
		for n := 1 + next(5); n > 0; n-- {
			parts = append(parts, words[next(len(words))])
		}
		text := strings.Join(parts, []string{" ", "", "."}[next(3)]) + []string{"", "."}[next(2)]
		if !plainWords(text) {
			continue
		}
		plain++
		if got, matches := redact.Apply(text, safeStringRedactions); matches != 0 {
			t.Fatalf("plainWords(%q) skips the rules, which redact it to %q", text, got)
		}
	}
	if plain < 1000 {
		t.Fatalf("only %d plain sentences were checked", plain)
	}
}

func BenchmarkBoundedStringFixedMessage(b *testing.B) {
	for b.Loop() {
		_, _ = BoundedString("Route generation activated.", MaximumMessageBytes, true)
	}
}

// errorCodeOf returns the typed error code carried by err, or "" for other errors
// (ErrorCodeOf before its removal).
func errorCodeOf(err error) ErrorCode {
	var typed *Error
	if errors.As(err, &typed) && typed != nil {
		return typed.Code
	}
	return ""
}

// TestRedactSecretsKeepsPathsAndHidesCredentials: an agent reading a failure still needs the path it names, but never a
// credential.
func TestRedactSecretsKeepsPathsAndHidesCredentials(t *testing.T) {
	text := "open /home/ana/project/notes.txt: denied; Authorization: Bearer abc.def.ghi; password=hunter2 token: \"s3cr3t\""
	got := RedactSecrets(text)
	for _, secret := range []string{"abc.def.ghi", "hunter2", "s3cr3t"} {
		if strings.Contains(got, secret) {
			t.Errorf("RedactSecrets kept %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "/home/ana/project/notes.txt") {
		t.Errorf("RedactSecrets removed the path: %s", got)
	}
}

// TestRedactSecretsHidesPaperboatTokensAndURLPasswords: `exec env` output reaches the agent.
func TestRedactSecretsHidesPaperboatTokensAndURLPasswords(t *testing.T) {
	text := "PB_RECIPE=pbr_" + strings.Repeat("a", 40) + "\nDATABASE_URL=postgres://dbuser:hunter2@db.internal/app\nbare pbat_" + strings.Repeat("B", 43) + " end"
	got := RedactSecrets(text)
	for _, secret := range []string{strings.Repeat("a", 40), "hunter2", strings.Repeat("B", 43)} {
		if strings.Contains(got, secret) {
			t.Errorf("RedactSecrets kept %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "db.internal/app") {
		t.Errorf("RedactSecrets removed more than the password: %s", got)
	}
}
