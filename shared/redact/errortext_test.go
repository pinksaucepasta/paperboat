package redact

import (
	"strings"
	"testing"
)

func TestErrorTextKeepsTheWordingAndNothingElse(t *testing.T) {
	for input, want := range map[string]string{
		"sync durable: lease conflict":                                                          "sync durable: lease conflict",
		"context deadline exceeded":                                                             "context deadline exceeded",
		"dial tcp 10.1.2.3:443: connect: connection refused":                                    "dial tcp <ip>: connect: connection refused",
		"dial tcp [2001:db8::7]:443: i/o timeout":                                               "dial tcp <ip>: i/o timeout",
		"read tcp 10.0.0.1:55100->192.0.2.9:443: read: connection reset by peer":                "read tcp <ip>-><ip>: read: connection reset by peer",
		"lookup api.customer.example.com: no such host":                                         "lookup <host>: no such host",
		"dial tcp: lookup buildbox on 127.0.0.53:53: no such host":                              "dial tcp: lookup <redacted> on <ip>: no such host",
		"send to marta@example.com failed":                                                      "send to <email> failed",
		`Get "https://user:hunter2@files.example.com/x": EOF`:                                   "Get <value>: EOF",
		"Get https://files.example.com/p?owner=backup: EOF":                                     "Get <url>: EOF",
		"open /home/marta/.paperboat/credential: permission denied":                             "open <path>: permission denied",
		`open C:\Users\marta\key: permission denied`:                                            "open <path>: permission denied",
		"machine mch_9f8e7d6c not found":                                                        "machine <id> not found",
		"user 4f1c2a9e-0b7d-4a53-9d0e-2f6b8a1c7e55 not found":                                   "user <id> not found",
		"account 1234567 not found with status 502":                                             "account <n> not found with status 502",
		"tunnel billing-api for workspace acme-payroll refused for user marta on orchid-laptop": "tunnel <redacted> for workspace <redacted> refused for user <redacted> on <redacted>",
		"unknown tunnel qzkvbnwmtr xqpltr":                                                      "unknown tunnel <redacted>",
		`tunnel "my secret project" already exists`:                                             "tunnel <value> already exists",
		`unterminated "value that never closes`:                                                 "unterminated <value>",
		"can't open 'the plan' now":                                                             "can't open <value> now",
		"owner=marta state=closed":                                                              "owner=<redacted> state=closed",
		"PAPERBOAT_DATABASE_DSN is required: SECRET EOF":                                        "PAPERBOAT_DATABASE_DSN is required: <redacted> EOF",
		"Zoë Brontë (Köln) refused":                                                             "<redacted> (<redacted>) refused",
		"":                                                                                      "",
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

func FuzzErrorText(f *testing.F) {
	for _, seed := range []string{"dial tcp 10.0.0.1:1: connection refused", `x "y" 'z' ` + "`w`", "a=b->c:(d) <ip> marta@x.org", "[::1]:80 ::: fe80::1%eth0"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		got := ErrorText(input)
		if len(got) > MaxErrorText {
			t.Fatalf("%d bytes", len(got))
		}
		if again := ErrorText(got); again != got {
			t.Fatalf("not stable: %q -> %q -> %q", input, got, again)
		}
		// Whatever the input, only listed words, placeholders, short numbers and punctuation come out.
		rest := got
		for placeholder := range placeholders {
			rest = strings.ReplaceAll(rest, placeholder, " ")
		}
		for _, word := range strings.FieldsFunc(rest, func(r rune) bool { return strings.ContainsRune(" .,:;!?()[]{}<>+*|%#&^~=", r) }) {
			word = strings.Trim(word, "'")
			lower := strings.ToLower(word)
			if errorWords[lower] || len(word) <= 3 && isNumber(word) || !strings.ContainsFunc(word, func(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' }) {
				continue
			}
			for _, part := range strings.FieldsFunc(lower, func(r rune) bool { return r == '-' || r == '/' || r == '_' }) {
				if !errorWords[part] && !(len(part) <= 3 && isNumber(part)) {
					t.Fatalf("%q came out of %q as %q", part, input, got)
				}
			}
		}
	})
}
