package anonymize

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
)

// Redactor applies the anonymizer to a support bundle's entries, at the default level: public IP addresses, IPv6 ULA,
// MAC addresses and domains get consistent placeholders; private and CGNAT IPv4 ranges and Paperboat's domains stay.
// Email addresses are always masked, whatever their domain. NetBird tells the anonymizer which structured fields hold
// a domain; here every JSON string value is one that may (an event value, health prose, a doctor reason), except the
// fields that name code. Plain text entries (profiles) hold only code names, so only known domains are replaced there.
type Redactor struct {
	anonymizer *Anonymizer
	seen       map[seenValue]string
}

type seenValue struct {
	code  bool
	value string
}

// codeFields hold identifiers of the program, which read like domains ("serve.go", "net.OpError",
// "paperboat.status/v1").
var codeFields = map[string]bool{
	"source_file": true, "hop_source_file": true, "source_function": true, "error_type": true, "error_chain": true,
	"caller": true, "daemon_version": true, "schema": true, "category": true, "code": true, "etag": true,
}

// NewRedactor returns a redactor for one bundle.
func NewRedactor() *Redactor {
	return &Redactor{anonymizer: NewAnonymizer(DefaultAddresses()), seen: map[seenValue]string{}}
}

// AddDomain makes domain known, so it is replaced wherever it appears afterwards.
func (r *Redactor) AddDomain(domain string) { r.anonymizer.AnonymizeDomain(domain) }

// Text rewrites a plain-text entry.
func (r *Redactor) Text(data []byte) []byte {
	return []byte(r.anonymizer.AnonymizeString(safe.MaskEmails(string(data))))
}

func (r *Redactor) value(value string, code bool) string {
	// Emails first, whole; then addresses and URLs, and last the bare domains left.
	result := r.anonymizer.AnonymizeString(safe.MaskEmails(value))
	if !code {
		result = safe.ReplaceDomains(result, func(domain string) string {
			// The anonymizer's own placeholders are left as they are.
			return r.anonymizer.AnonymizeDomain(domain)
		})
	}
	return result
}

// A string and, when it is an object key, the colon after it.
var jsonString = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"(\s*:)?`)

// JSON rewrites a JSON or NDJSON entry one string value at a time, so a replacement never runs past its value (the
// anonymizer reads a URL up to the next space, and compact JSON has none) and the rest keeps its bytes.
func (r *Redactor) JSON(data []byte) []byte {
	key := ""
	return jsonString.ReplaceAllFunc(data, func(token []byte) []byte {
		if token[len(token)-1] == ':' {
			key = string(token[1:bytes.LastIndexByte(token, '"')])
			return token
		}
		// Without one of these there is no address, domain, URL or email.
		if !bytes.ContainsAny(token, ".:-@\\") {
			return token
		}
		var value string
		if json.Unmarshal(token, &value) != nil {
			return token
		}
		cached := seenValue{codeFields[key], value}
		replaced, known := r.seen[cached]
		if !known {
			if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
				return token
			}
			replaced = r.value(value, cached.code)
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
