package safe

import (
	"strings"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/redact"
)

const (
	// RedactedValue is the only replacement used for secret-like values.
	RedactedValue = "[REDACTED]"

	// Field bounds shared by health summaries, repair actions and event messages.
	MaximumSummaryBytes = 256
	MaximumRepairBytes  = 256
	MaximumMessageBytes = 512
)

var secretStringRedactions = []redact.Rule{
	{Pattern: lazyre.New(`(?is)-----BEGIN (?:[A-Z0-9 ]* )?PRIVATE KEY-----.*?-----END (?:[A-Z0-9 ]* )?PRIVATE KEY-----`), Replacement: RedactedValue},
	{Pattern: lazyre.New(`(?im)^\s*(?:authorization|proxy-authorization|cookie|set-cookie)\s*:\s*.*$`), Replacement: RedactedValue},
	{Pattern: lazyre.New(`(?i)\b(?:Bearer|Basic)\s+[A-Za-z0-9._~+/=-]+`), Replacement: RedactedValue},
	{Pattern: lazyre.New(`(?i)("(?:authorization|proxy_authorization|cookie|set_cookie|token|access_token|refresh_token|password|passwd|secret|api_key|client_secret|private_key|credential|credential_ref|credential_reference|secret_ref|token_ref|signed_url)"\s*:\s*)"[^"]*"`), Replacement: `${1}"` + RedactedValue + `"`},
	{Pattern: lazyre.New(`(?i)((?:authorization|proxy[_-]?authorization|cookie|set[_-]?cookie|token|access[_-]?token|refresh[_-]?token|password|passwd|secret|api[_-]?key|client[_-]?secret|private[_-]?key|credential(?:[_-]?(?:ref|reference))?|secret[_-]?ref|token[_-]?ref|signed[_-]?url)\s*[=:]\s*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;]+)`), Replacement: `${1}` + RedactedValue},
	{Pattern: lazyre.New(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`), Replacement: RedactedValue},
	{Pattern: lazyre.New(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`), Replacement: RedactedValue},
	{Pattern: lazyre.New(`\bgh[opusr]_[A-Za-z0-9]{20,}\b`), Replacement: RedactedValue},
	{Pattern: lazyre.New(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`), Replacement: RedactedValue},
	{Pattern: lazyre.New(`\bsk_(?:live|test)_[A-Za-z0-9]{16,}\b`), Replacement: RedactedValue},
}

// emailRule is the one definition of an email address to mask.
var emailRule = redact.Rule{Pattern: lazyre.New(`(?i)\b[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}\b`), Replacement: RedactedValue}

// MaskEmails replaces every email address in value: an address is never kept in anything that leaves the machine.
func MaskEmails(value string) string {
	value, _ = redact.Apply(value, []redact.Rule{emailRule})
	return value
}

// firstTokenRule is where secretStringRedactions turns to plain token shapes (JWT, AWS, GitHub, Slack, Stripe). The rules before it need a
// space, quote, '=', ':' or '-----BEGIN' and cannot match text of OpaqueID's alphabet ([A-Za-z0-9_-]); safe_test.go checks that.
const firstTokenRule = 5

var safeStringRedactions = append(append([]redact.Rule(nil), secretStringRedactions...), []redact.Rule{
	emailRule,
	{Pattern: lazyre.New(`(?i)\b[a-z][a-z0-9+.-]*://[^\s]+`), Replacement: RedactedValue},
	homePathRule,
	{Pattern: lazyre.New(`\b(?:account|actor|assignment|certificate|connector|correlation|machine|domain|edge|host|operation|process|request|resource|route|session|tunnel)_[A-Za-z0-9_.:-]+\b`), Replacement: RedactedValue},
	{Pattern: domainPattern, Replacement: RedactedValue},
}...)

// homePathRule is the one definition of a path under a user's home directory, which names the user.
var homePathRule = redact.Rule{Pattern: lazyre.New(`(?i)(?:/Users/|/home/|[A-Z]:\\Users\\)[^\s,;]+`), Replacement: RedactedValue}

// agentTextRedactions are Paperboat's own secret formats and the password in a URL: kept out of secretStringRedactions
// because OpaqueID must still accept minted IDs, and these shapes could spell one.
var agentTextRedactions = append(append([]redact.Rule(nil), secretStringRedactions...), []redact.Rule{
	{Pattern: regexp.MustCompile(`\bpb(?:at|r|ce|native|sig|tok)_[A-Za-z0-9_-]{16,}`), Replacement: RedactedValue},
	{Pattern: regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://)[^\s/@:]*:[^\s/@]+@`), Replacement: `${1}` + RedactedValue + `@`},
}...)

// RedactSecrets replaces secret-like values (keys, tokens, credentials, Paperboat's own tokens, URL passwords) in value
// and keeps everything else, paths included: for text a person or an agent reads, where a path is part of the answer.
func RedactSecrets(value string) string {
	value, _ = redact.Apply(value, agentTextRedactions)
	return value
}

var secretAndPathRedactions = append(append([]redact.Rule(nil), secretStringRedactions...), homePathRule)

// RedactSecretsAndPaths replaces secret-like values (keys, tokens, credentials) and home-directory paths in value. It
// leaves addresses, URLs and domains to the caller, so an anonymizer can give them consistent placeholders.
func RedactSecretsAndPaths(value string) string {
	value, _ = redact.Apply(value, secretAndPathRedactions)
	return value
}

// domainPattern is the one definition of a word that reads as a domain or host name.
var domainPattern = lazyre.New(`(?i)\b(?:[a-z0-9-]+\.)+[a-z]{2,}\b`)

// ReplaceDomains replaces every domain-shaped word in value with replace's answer.
func ReplaceDomains(value string, replace func(string) string) string {
	return domainPattern.ReplaceAllStringFunc(value, replace)
}

// BoundedString redacts, strips control characters from and truncates value to
// maximum bytes. With required set it rejects a value that is empty afterwards.
func BoundedString(value string, maximum int, required bool) (string, error) {
	if maximum <= 0 || !utf8.ValidString(value) {
		return "", NewError(ErrorInvalidString, "construct telemetry")
	}
	if !plainWords(value) {
		value, _ = redact.Apply(value, safeStringRedactions)
	}
	value = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f:
			return -1
		default:
			return r
		}
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	if required && value == "" {
		return "", NewError(ErrorInvalidString, "construct telemetry")
	}
	if len(value) > maximum {
		value = value[:maximum]
		for !utf8.ValidString(value) {
			value = value[:len(value)-1]
		}
	}
	return value, nil
}

// plainWords reports text no rule of safeStringRedactions can match: ASCII letters, digits and spaces, with one full stop at the
// end. Every rule needs another character, except the Bearer/Basic and AWS key ones, whose words are ruled out here. The fixed
// sentences programs log pass it: running all fifteen rules on them was 29% of an edge's CPU per request.
func plainWords(value string) bool {
	value = strings.TrimSuffix(value, ".")
	for i := range len(value) {
		c := value[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == ' ') {
			return false
		}
	}
	lower := strings.ToLower(value)
	return !containsAny(lower, "bearer", "basic", "akia", "asia")
}

// OpaqueID validates bounded identity fields without interpreting their
// spelling as a resource type. Free text and recognizable credential material
// must never become durable telemetry identity.
func OpaqueID(value string) bool {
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
	// Every identifier of every request passes here (30% of an edge's CPU at 150 req/s when it ran all ten rules): a token shape
	// starts with one of these, so most values skip the regexps.
	if containsAny(value, "AKIA", "ASIA", "gh", "xox", "sk_", "eyJ") {
		for _, rule := range secretStringRedactions[firstTokenRule:] {
			if rule.Pattern.MatchString(value) {
				return false
			}
		}
	}
	return true
}

func containsAny(value string, parts ...string) bool {
	for _, part := range parts {
		if strings.Contains(value, part) {
			return true
		}
	}
	return false
}

// StoredText reports whether value is already in the form BoundedString would
// produce, so a stored or imported value is never trusted without re-checking.
func StoredText(value string, maximum int) bool {
	clean, err := BoundedString(value, maximum, true)
	return err == nil && clean == value
}
