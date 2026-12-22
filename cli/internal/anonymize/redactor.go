package anonymize

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
	"golang.org/x/net/publicsuffix"
)

// Redactor applies the anonymizer to a support bundle's entries: public IP addresses, IPv6 ULA, MAC addresses and
// domains get consistent placeholders; private and CGNAT IPv4 ranges and the service's own domain stay.
// Email addresses are always masked, whatever their domain. NetBird tells the anonymizer which structured fields hold
// a domain; here every JSON string value is one that may (an event value, health prose, a doctor reason), except the
// fields that name code. Plain text entries (profiles) hold only code names, so only known domains are replaced there.
type Redactor struct {
	anonymizer *Anonymizer
	seen       map[seenValue]string
	rename     func(string) string
	labels     []*regexp.Regexp // known domains of one label (AddDomain)
}

type seenValue struct {
	key   string
	value string
}

// codeFields hold identifiers of the program, which read like domains ("serve.go", "net.OpError",
// "paperboat.status/v1").
var codeFields = map[string]bool{
	"source_file": true, "hop_source_file": true, "source_function": true, "error_type": true,
	"caller": true, "daemon_version": true, "schema": true, "category": true, "code": true, "etag": true,
}

// mixedFields name code but may carry an error's message too ("*net.OpError: dial tcp: lookup nas.home.lan"): their
// domains are replaced, except words of Go code's shape.
var mixedFields = map[string]bool{"error_chain": true}

// goCodeShape reads "net.OpError", "fmt.wrapError" and "serve.go" as code: host names are lower case and never end
// in ".go" here.
func goCodeShape(word string) bool {
	return strings.HasSuffix(word, ".go") || strings.ToLower(word) != word
}

// NewRedactor returns a redactor for one bundle. serviceURL is the build's API address: the names under its
// registrable domain (the API, the installer, relays) stay readable. It must be the build's own, never a
// user-configured server, whose domain may name the user. Empty or an IP address keeps no domain.
func NewRedactor(serviceURL string) *Redactor {
	anonymizer := NewAnonymizer(DefaultAddresses())
	anonymizer.keptDomain = registrableDomain(serviceURL)
	return &Redactor{anonymizer: anonymizer, seen: map[seenValue]string{}}
}

// registrableDomain is serviceURL's host reduced to one label under its public suffix, or empty.
func registrableDomain(serviceURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(serviceURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if _, err := netip.ParseAddr(host); err == nil {
		return ""
	}
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return domain
}

// RenamePeers sets the replacement of peers' names (their aliases), applied to every string value outside code fields.
func (r *Redactor) RenamePeers(rename func(string) string) { r.rename = rename }

// AddDomain makes domain known, so it is replaced wherever it appears afterwards.
func (r *Redactor) AddDomain(domain string) {
	if !strings.Contains(domain, ".") {
		// One label does not read as a domain. The same word with more behind it (label.dev) is another name.
		r.labels = append(r.labels, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(domain)+`\b(?:\.[a-z0-9-]+)?`))
		return
	}
	r.anonymizer.AnonymizeDomain(domain)
}

func (r *Redactor) known(value string) string {
	for _, label := range r.labels {
		value = label.ReplaceAllStringFunc(value, func(word string) string {
			if strings.Contains(word, ".") {
				return word
			}
			return "[REDACTED]"
		})
	}
	return r.anonymizer.AnonymizeString(safe.MaskEmails(safe.RedactSecretsAndPaths(value)))
}

// Text rewrites a plain-text entry.
func (r *Redactor) Text(data []byte) []byte {
	return []byte(r.known(string(data)))
}

func (r *Redactor) value(value, key string) string {
	// Secrets and home paths first, then emails whole; then addresses and URLs, and last the bare domains left.
	result := r.known(value)
	if codeFields[key] {
		return result
	}
	mixed := mixedFields[key]
	result = safe.ReplaceDomains(result, func(domain string) string {
		if mixed && goCodeShape(domain) {
			return domain
		}
		// The anonymizer's own placeholders are left as they are.
		return r.anonymizer.AnonymizeDomain(domain)
	})
	if r.rename != nil && !mixed {
		result = r.rename(result)
	}
	return result
}

// A string and, when it is an object key, the colon after it.
var jsonString = lazyre.New(`"(?:[^"\\\n]|\\.)*"(\s*:)?`)

// JSON rewrites a JSON or NDJSON entry one string value at a time, so a replacement never runs past its value (the
// anonymizer reads a URL up to the next space, and compact JSON has none) and the rest keeps its bytes.
func (r *Redactor) JSON(data []byte) []byte {
	key := ""
	return jsonString.ReplaceAllFunc(data, func(token []byte) []byte {
		if token[len(token)-1] == ':' {
			key = string(token[1:bytes.LastIndexByte(token, '"')])
			return token
		}
		var value string
		if json.Unmarshal(token, &value) != nil {
			return []byte(`"` + safe.RedactedValue + `"`)
		}
		cached := seenValue{key, value}
		replaced, known := r.seen[cached]
		if !known {
			if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
				return token
			}
			replaced = r.value(value, key)
			r.seen[cached] = replaced
		}
		if replaced == value {
			return token
		}
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if encoder.Encode(replaced) != nil {
			return []byte(`"` + safe.RedactedValue + `"`)
		}
		return []byte(strings.TrimSuffix(encoded.String(), "\n"))
	})
}
