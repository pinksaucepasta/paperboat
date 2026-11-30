package redact

import (
	"strings"
	"testing"
)

func TestErrorTextKeepsTheWordingAndAddressesAndNothingElse(t *testing.T) {
	for input, want := range map[string]string{
		"sync durable: lease conflict": "sync durable: lease conflict",
		"context deadline exceeded":    "context deadline exceeded",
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
			if !strings.Contains(strings.ToLower(input), "zqx") && strings.Contains(strings.ToLower(got), "zqx") {
				t.Fatalf("a value came out of %q as %q", text, got)
			}
		}
	})
}
