package redact

import (
	"strings"
	"testing"
)

func TestErrorTextKeepsTheWordingAndAddressesAndNothingElse(t *testing.T) {
	for input, want := range map[string]string{
		"sync durable: lease conflict": "sync durable: lease conflict",
		"context deadline exceeded":    "context deadline exceeded",
		"the server's keys changed":    "the server's keys changed",
		"marta's keys changed":         "<redacted> keys changed",
		// IP addresses stay.
		"dial tcp 10.1.2.3:443: connect: connection refused":                     "dial tcp 10.1.2.3:443: connect: connection refused",
		"dial tcp [2001:db8::7]:443: i/o timeout":                                "dial tcp [2001:db8::7]:443: i/o timeout",
		"read tcp 10.0.0.1:55100->192.0.2.9:443: read: connection reset by peer": "read tcp 10.0.0.1:55100->192.0.2.9:443: read: connection reset by peer",
		"dial tcp: lookup buildbox on 127.0.0.53:53: no such host":               "dial tcp: lookup <redacted> on 127.0.0.53:53: no such host",
		"no route to 2001:db8:: (down)":                                          "no route to 2001:db8:: (down)",
		"refused (192.0.2.1:80): fe80::1:":                                       "refused (192.0.2.1:80): fe80::1:",
		"dial udp [fe80::1%acme-payroll]:53: connection refused":                 "dial udp [fe80::1]:53: connection refused",
		`address "10.0.0.7" is not allowed`:                                      "address 10.0.0.7 is not allowed",
		`Get "https://marta:hunter2@203.0.113.7:443/p?token=abc": EOF`:           "Get https://203.0.113.7:443: EOF",
		"connect https://[2001:db8::7]/acme-payroll failed":                      "connect https://[2001:db8::7] failed",
		"connect marta://203.0.113.7/x failed":                                   "connect <url> failed",
		// Names, URLs, email addresses and identifiers go.
		"lookup api.customer.example.com: no such host":                                         "lookup <host>: no such host",
		"send to marta@example.com failed":                                                      "send to <email> failed",
		`Get "https://user:hunter2@files.example.com/x": EOF`:                                   "Get <value>: EOF",
		"Get https://files.example.com/p?owner=backup: EOF":                                     "Get <url>: EOF",
		"machine mch_9f8e7d6c not found":                                                        "machine <id> not found",
		"user 4f1c2a9e-0b7d-4a53-9d0e-2f6b8a1c7e55 not found":                                   "user <id> not found",
		"account 1234567 not found with status 502":                                             "account <n> not found with status 502",
		"tunnel billing-api for workspace acme-payroll refused for user marta on orchid-laptop": "tunnel <redacted> for workspace <redacted> refused for user <redacted> on <redacted>",
		"unknown tunnel qzkvbnwmtr xqpltr":                                                      "unknown tunnel <redacted>",
		`tunnel "my secret project" already exists`:                                             "tunnel <value> already exists",
		`unterminated "value that never closes`:                                                 "unterminated <value>",
		"can't open 'the plan' now":                                                             "can't open <value> now",
		// A home directory's user name goes; the rest of the path keeps only the system's and the programs' parts.
		"open /home/marta/.paperboat/credential: permission denied": "open /home/<user>/.paperboat/credential: permission denied",
		"open /home/backup/config.json: permission denied":          "open /home/<user>/config.json: permission denied",
		"open /Users/marta.k/Library/acme-payroll.json: EOF":        "open /Users/<user>/Library/<redacted>: EOF",
		`open C:\Users\marta\key: permission denied`:                `open C:\Users\<user>\key: permission denied`,
		"open //home//marta: permission denied":                     "open //home//<user>: permission denied",
		// Credentials and tokens go, even when they read like words.
		"Authorization: Bearer session refused":          "Authorization: Bearer <redacted> refused",
		"login refused: password=secret":                 "login refused: password=<redacted>",
		"token=backup rejected":                          "token=<redacted> rejected",
		"invalid token pbt_9f8e7d6c5b4a":                 "invalid token <id>",
		"owner=marta state=closed":                       "owner=<redacted> state=closed",
		"PAPERBOAT_DATABASE_DSN is required: SECRET EOF": "PAPERBOAT_DATABASE_DSN is required: <redacted> EOF",
		"Zoë Brontë (Köln) refused":                      "<redacted> (<redacted>) refused",
		"":                                               "",
	} {
		got := ErrorText(input)
		if got != want {
			t.Errorf("ErrorText(%q) = %q, want %q", input, got, want)
		}
		if again := ErrorText(got); again != got {
			t.Errorf("not stable: ErrorText(%q) = %q", got, again)
		}
	}
}

const testUUID = "0f8fad5b-d9cb-469f-a165-70867728950e"

// The programs' own record IDs, error codes and Go names are what a report is debugged by.
func TestErrorTextNeverEatsOurIDsErrorCodesOrGoNames(t *testing.T) {
	for _, kept := range []string{
		"machine_" + testUUID, "tunnel_" + testUUID, "route_" + testUUID, "support_" + testUUID, "request_" + testUUID,
		"correlation_" + testUUID, "tunnel_" + testUUID, "rte_tunnel_" + testUUID + "_default",
		"operation_0123456789abcdef0123456789abcdef",
		"billing_unavailable", "runtime_carrier_stale", "operator_unavailable", "connection_refused",
		"context.Canceled", "sql.ErrNoRows", "main.run", "net/http.(*Transport).RoundTrip", "net/http.(*conn).serve",
		"datacarrier.(*Session).open", "datacarrier",
		"github.com/pinksaucepasta/paperboat/shared/redact",
		"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier.(*Session).open.func1",
	} {
		input := "failed " + kept + ": lease conflict"
		if got := ErrorText(input); got != input {
			t.Errorf("ErrorText(%q) = %q", input, got)
		}
	}
	for _, path := range strings.Fields(goPackageList) {
		if symbol := path + ".(*Type).method"; len(symbol) <= MaxErrorText && ErrorText(symbol) != symbol {
			t.Errorf("ErrorText(%q) = %q", symbol, ErrorText(symbol))
		}
	}
	for input, want := range map[string]string{
		"open /var/lib/paperboat/machine_" + testUUID + ".json: EOF": "open /var/lib/paperboat/machine_" + testUUID + ".json: EOF",
		// An ID of a kind that may act as a credential or names a user, and a name that only starts like an ID.
		"token_" + testUUID:   "<id>",
		"session_" + testUUID: "<id>",
		"user_" + testUUID:    "<id>",
		"machine_marta":       "<redacted>",
		"marta_laptop":        "<redacted>",
		// Host names are not Go names.
		"server.example.com": "<host>",
		"api.marta.local":    "<host>",
		"main.example.com":   "<host>",
		"http.marta":         "<host>",
	} {
		if got := ErrorText(input); got != want {
			t.Errorf("ErrorText(%q) = %q, want %q", input, got, want)
		}
	}
}

// A short function name is kept when its package is the programs' own, or where only Go writes one. A host name that
// looks like it is redacted wherever it stands.
func TestErrorTextKeepsShortGoNamesButNoHostNames(t *testing.T) {
	for _, input := range []string{
		"datacarrier.open: lease conflict",
		"failed datacarrier.open with EOF",
		"sync datacarrier.open.func1 failed",
		"yamux.dial: connection refused",
		"serve: yamux.dial: connection refused",
		"yamux.dial() failed",
		"yamux.dial(...) failed",
		"created by yamux.dial",
	} {
		if got := ErrorText(input); got != input {
			t.Errorf("ErrorText(%q) = %q", input, got)
		}
	}
	for input, want := range map[string]string{
		"foo.lan":                                "<host>",
		"foo.lan: connection refused":            "<host>: connection refused",
		"dial tcp: foo.lan: connection refused":  "dial tcp: <host>: connection refused",
		"dial tcp: lookup foo.lan: no such host": "dial tcp: lookup <host>: no such host",
		"lookup foo.lan on 10.0.0.1:53":          "lookup <host> on 10.0.0.1:53",
		"created by foo.lan":                     "created by <host>",
		"foo.lan() failed":                       "<redacted>) failed",
		// A host name that starts like one of the programs' packages.
		"datacarrier.lan: connection refused": "<host>: connection refused",
		"lookup api.local failed":             "lookup <host> failed",
		"nas.marta.lan: EOF":                  "<host>: EOF",
		// Elsewhere in the text an unknown package's name reads as a host's.
		"lookup yamux.dial failed": "lookup <host> failed",
		// What a frame was called with is redacted like any other words.
		"yamux.dial(0xc000123456, marta) failed": "yamux.dial(<id>, <redacted>) failed",
	} {
		if got := ErrorText(input); got != want {
			t.Errorf("ErrorText(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestResponseTextKeepsTheCodeOfAJSONAnswerAndNoValue(t *testing.T) {
	for input, want := range map[string]string{
		`{"code":"invalid_request"}`: "{code: invalid_request}",
		`{"code":"conflict","message":"tunnel \"orchid\" exists","request_id":"request_` + testUUID + `"}`: "{code: conflict, message: tunnel <value> exists, request_id: request_" + testUUID + "}",
		"upstream said \"orchid\"": "upstream said <value>",
	} {
		if got := ResponseText(input); got != want {
			t.Errorf("ResponseText(%q) = %q, want %q", input, got, want)
		}
	}
	got := ResponseText(`{"email":"marta@example.com","host":"files.acme-payroll.dev","path":"/home/marta/x","token":"pbt_9f8e7d6c","at":"203.0.113.7:443`)
	for _, leaked := range []string{"marta", "acme-payroll", "pbt_9f8e7d6c"} {
		if strings.Contains(got, leaked) {
			t.Errorf("%q came out: %q", leaked, got)
		}
	}
	if !strings.Contains(got, "203.0.113.7:443") {
		t.Errorf("the address was lost: %q", got)
	}
}

func TestErrorTextIsBoundedAndStable(t *testing.T) {
	for _, input := range []string{
		// Found by FuzzErrorText: one pass over the result of one pass changed it.
		"$$)000000000 000000000",
		strings.Repeat("connection refused ", 1000),
		strings.Repeat("marta ", 5000),
		strings.Repeat("x", 1<<20),
		"a\x00b\nc\td\xff\xfe e",
		"((((((((((::::::::::))))))))))",
		strings.Repeat("a:", 2000),
		strings.Repeat("=", 3000) + strings.Repeat("->", 3000),
		`"` + strings.Repeat(`\`, 4000),
	} {
		got := ErrorText(input)
		if len(got) > MaxErrorText {
			t.Errorf("%d bytes", len(got))
		}
		for _, r := range got {
			if r < 0x20 || r > 0x7e {
				t.Fatalf("not printable ASCII: %q", got)
			}
		}
		if again := ErrorText(got); again != got {
			t.Errorf("not stable: %q -> %q", got, again)
		}
	}
}

// Whatever surrounds it, a value that is not wording and not an address never comes out: a marker word on its own,
// glued to the input and in each place a value hides.
func FuzzErrorText(f *testing.F) {
	for _, seed := range []string{
		"dial tcp 10.0.0.1:1: connection refused", `x "y" 'z' ` + "`w`", "a=b->c:(d) <url> marta@x.org", "[::1]:80 ::: fe80::1%",
		"https://1.2.3.4/", "https://[::1]", "/home/", `C:\Users\`, "token=", "Bearer ", "fe80::1%", "\"10.0.0.1",
		"a.b(0x1, ", "created by a.b", "a: a.b:",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		const marker = "zqxjmarker"
		for _, text := range []string{input, input + marker, input + " " + marker, input + marker + "@example.com", "/home/" + marker + " " + input, input + " " + marker + "=" + marker} {
			got := ErrorText(text)
			if len(got) > MaxErrorText {
				t.Fatalf("%d bytes", len(got))
			}
			for _, r := range got {
				if r < 0x20 || r > 0x7e {
					t.Fatalf("not printable ASCII: %q from %q", got, text)
				}
			}
			if again := ErrorText(got); again != got {
				t.Fatalf("not stable: %q -> %q -> %q", text, got, again)
			}
			if !strings.Contains(strings.ToLower(input), "zqx") && strings.Contains(strings.ToLower(withoutGoNames(got)), "zqx") {
				t.Fatalf("a value came out of %q as %q", text, got)
			}
		}
	})
}

// withoutGoNames drops the words kept because they are written as Go names.
func withoutGoNames(text string) string {
	var out []string
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(" :,;=[]{}", r) }) {
		name := strings.TrimRight(strings.TrimLeft(word, openingPunct), closingPunct)
		// "pkg.work" is also kept in a stack frame and as an error's prefix.
		if !goName(name) && (name == "" || shortSymbol.FindString(name) != name) {
			out = append(out, word)
		}
	}
	return strings.Join(out, " ")
}

// "detail" stands for caller-supplied text in code and tests; it must never be a word an error text keeps.
func TestErrorTextRedactsPlaceholderWords(t *testing.T) {
	for _, word := range []string{"detail", "details"} {
		if got := ErrorText("private close " + word); strings.Contains(got, word) {
			t.Errorf("ErrorText kept %q: %q", word, got)
		}
	}
}
