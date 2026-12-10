package redact

import (
	"strings"
	"testing"
	"time"
)

const exportUUID = "4f1c2a9e-0b7d-4a53-9d0e-2f6b8a1c7e55"

func TestExportErrorTextReplacesAddressesAndOwnIDs(t *testing.T) {
	for input, want := range map[string]string{
		"dial tcp 10.1.2.3:443: connect: connection refused":                     "dial tcp <ip>: connect: connection refused",
		"dial tcp [2001:db8::7]:443: i/o timeout":                                "dial tcp <ip>: i/o timeout",
		"read tcp 10.0.0.1:55100->192.0.2.9:443: read: connection reset by peer": "read tcp <ip>-><ip>: read: connection reset by peer",
		"dial tcp: lookup buildbox on 127.0.0.53:53: no such host":               "dial tcp: lookup <redacted> on <ip>: no such host",
		"no route to 2001:db8:: (down)":                                          "no route to <ip> (down)",
		"refused (192.0.2.1:80): fe80::1:":                                       "refused (<ip>): <ip>:",
		"dial udp [fe80::1%acme-payroll]:53: connection refused":                 "dial udp <ip>: connection refused",
		"bad prefix 10.0.0.0/8 and 2001:db8::/32":                                "bad prefix <ip> and <ip>",
		"mapped ::ffff:192.0.2.1 failed":                                         "mapped <ip> failed",
		"loopback ::1 and 0.0.0.0":                                               "loopback <ip> and <ip>",
		`address "10.0.0.7" is not allowed`:                                      "address <ip> is not allowed",
		`Get "https://marta:hunter2@203.0.113.7:443/p?token=abc": EOF`:           "Get https://<ip>: EOF",
		"connect https://[2001:db8::7]/acme-payroll failed":                      "connect https://<ip> failed",
		"machine machine_" + exportUUID + " not found":                           "machine <id> not found",
		"machine_" + exportUUID + ": lease_" + exportUUID + " lost":              "<id>: <id> lost",
		"(tunnel_" + exportUUID + ") refused":                                    "(<id>) refused",
		"open /var/lib/paperboat/machine_" + exportUUID + ".json: EOF":           "open /var/lib/paperboat/<id>.json: EOF",
		"machine_" + exportUUID + " at 10.0.0.1:22 refused":                      "<id> at <ip> refused",
		// Nothing to replace stays as ErrorText has it.
		"sync durable: lease conflict":                  "sync durable: lease conflict",
		"context deadline exceeded":                     "context deadline exceeded",
		"machine mch_9f8e7d6c not found":                "machine <id> not found",
		"user " + exportUUID + " not found":             "user <id> not found",
		"lookup api.customer.example.com: no such host": "lookup <host>: no such host",
		"token_" + exportUUID + " rejected":             "<id> rejected",
		"connect marta://203.0.113.7/x failed":          "connect <url> failed",
	} {
		got := ExportErrorText(input)
		if got != want {
			t.Errorf("ExportErrorText(%q) = %q, want %q", input, got, want)
		}
		if again := ExportErrorText(got); again != got {
			t.Errorf("not stable: %q -> %q", got, again)
		}
		if again := ErrorText(got); again != got {
			t.Errorf("ErrorText changes the export form: %q -> %q", got, again)
		}
	}
}

// Text with no address or own ID is what ErrorText makes of it: version numbers and clock times are not addresses.
func TestExportErrorTextLeavesOtherTextAsErrorTextHasIt(t *testing.T) {
	for _, input := range []string{
		"unsupported version 1.2.3 at 12:30:45 status 502", "dead:beef cafe.babe feed face added decade bad.1.2.3.x",
		"bad prefix 10.0.0.1/999", "listen :8080 failed", "lease conflict at 1:2", "::", "ratio 3:4:5 of 1.5",
	} {
		want := ErrorText(input)
		if got := ExportErrorText(input); got != want {
			t.Errorf("ExportErrorText(%q) = %q, want %q", input, got, want)
		}
	}
}

// ErrorText is what local diagnostics keep: the same texts still carry their addresses and IDs.
func TestErrorTextStillKeepsAddressesAndOwnIDsLocally(t *testing.T) {
	text := "machine_" + exportUUID + " at [2001:db8::7]:22 refused"
	if got := ErrorText(text); got != text {
		t.Errorf("ErrorText(%q) = %q", text, got)
	}
}

// An address joined to a word by a colon is still found, and what is not an address stays.
func TestExportAddressFindsAddressesJoinedByColons(t *testing.T) {
	for input, want := range map[string]string{
		"1:10.0.0.1": "1:<ip>", "bad:10.0.0.1": "bad:<ip>", "4:10.0.0.1": "4:<ip>", "10.0.0.1:443:bad": "<ip>:bad",
		"10.0.0.1:443:": "<ip>:", "10.0.0.1.": "<ip>.", "::1": "<ip>", "dead:beef": "dead:beef",
		"1.2.3": "1.2.3", "2026.11.20.0": "2026.11.20.0", "12:30:45": "12:30:45",
	} {
		if got := exportAddress(input); got != want {
			t.Errorf("exportAddress(%q) = %q, want %q", input, got, want)
		}
	}
}

// "::1" grows to "<ip>", so the result is cut back to the bound ErrorText gives.
func TestExportErrorTextStaysWithinTheBound(t *testing.T) {
	for _, input := range []string{strings.Repeat("::1 ", 50), strings.Repeat("::1", 70), strings.Repeat("a ::1 ", 40)} {
		got := ExportErrorText(input)
		if len(got) > MaxErrorText {
			t.Errorf("%d bytes from %q: %q", len(got), input, got)
		}
		if again := ExportErrorText(got); again != got {
			t.Errorf("not stable: %q -> %q", got, again)
		}
	}
}

// A long run of address characters costs time in proportion to its length, not its square.
func TestExportAddressIsLinearOnLongRuns(t *testing.T) {
	for _, input := range []string{strings.Repeat(":", 4096), strings.Repeat("a:", 2048), strings.Repeat("1.", 2048)} {
		start := time.Now()
		// "a:a:a:a:a:a:a:a" and "1.1.1.1" are addresses, so only the time is checked.
		exportAddress(input)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("%d bytes took %v", len(input), elapsed)
		}
	}
	// The longest address, a bracketed full IPv6 with a port, is still found.
	longest := "[0000:0000:0000:0000:0000:0000:0000:0000]:65535"
	if got := exportAddress(longest); got != "<ip>" {
		t.Errorf("exportAddress(%q) = %q", longest, got)
	}
}
