package reporting

import (
	"strings"
	"testing"
)

func TestSafeLogMessage(t *testing.T) {
	for message, want := range map[string]string{
		"": "",
		"relay mesh directory could not be cleared": "relay mesh directory could not be cleared",
		"tunnel_forward_failed":                     "tunnel_forward_failed",
		"server node cannot serve its regional name; check that its HTTPS port is free": "server node cannot serve its regional name; check that its HTTPS port is free",
		"break-glass step failed (it is retried) - see 503":                             "break-glass step failed (it is retried) - see 503",
		"mail to person@example.com failed":                                             "mail to [redacted] failed",
		"dsn https://abc@glitchtip.example.com/2":                                       "dsn [redacted]",
		"cookie: session=abc; Bearer eyJhbGciOiJIUzI1NiJ9.e30.sig":                      "cookie: [redacted] Bearer [redacted]",
		"dial 10.0.0.7:443 from [2001:db8::1] failed":                                   "dial [redacted] from [redacted] failed",
		"open /home/person/.ssh/id_ed25519":                                             "open [redacted]",
		"node node_01234567-89ab-4def-8123-456789abcdef gone":                           "node [redacted] gone",
		"key abcdefghijklmnopqrstuvwxyzabcdef rejected":                                 "key [redacted] rejected",
		"code 123456 expired":                                                           "code [redacted] expired",
		"host build.internal.example unreachable":                                       "host [redacted] unreachable",
		"émile@exämple.test":                                                            "[redacted]",
	} {
		got := SafeLogMessage(message)
		if got != want {
			t.Errorf("SafeLogMessage(%q) = %q, want %q", message, got, want)
		}
		if again := SafeLogMessage(got); again != got {
			t.Errorf("not stable for %q: %q then %q", message, got, again)
		}
	}
}

func TestSafeLogMessageIsBounded(t *testing.T) {
	long := SafeLogMessage(strings.Repeat("failure ", 10_000))
	if len(long) > maxLogMessage || SafeLogMessage(long) != long {
		t.Fatalf("len=%d", len(long))
	}
	// A token cut by the input bound must not survive as a letters-only fragment.
	cut := SafeLogMessage(strings.Repeat(" ", maxLogMessageInput-8) + "secretab9999999999")
	if strings.Contains(cut, "secret") {
		t.Fatalf("fragment kept: %q", cut)
	}
}
